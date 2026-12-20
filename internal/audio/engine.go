// SPDX-License-Identifier: GPL-3.0-or-later

package audio

import (
	"context"
	"encoding/binary"
	"log"
	"math"
	"sync"
	"time"
)

const (
	radioRate = 16000
	devRate   = 48000
	block     = radioRate / 100 // samples in one 10 ms packet
	maxGap    = 50              // longest run of lost packets filled with silence
	maxDrift  = 300e-6          // speed correction, inaudible and harmless to decoders
	quiet     = -60.0           // dBFS; below this while transmitting there is no signal
)

// Options of an Engine.
type Options struct {
	RXDevice, TXDevice string // empty: find or make virtual devices
	RXGain, TXGain     float64
	Buffer             time.Duration // receive buffer against network jitter
}

// Status is a snapshot for the status page.
type Status struct {
	Input     string  `json:"input"`  // what to choose in the program
	Output    string  `json:"output"` // "
	RXLevel   float64 `json:"rx_level"`
	TXLevel   float64 `json:"tx_level"`
	BufferMS  float64 `json:"buffer_ms"`
	DriftPPM  float64 `json:"drift_ppm"`
	Lost      int     `json:"lost"`
	Underruns int     `json:"underruns"`
	Clipped   bool    `json:"tx_clipped"`
	RXError   string  `json:"rx_error,omitempty"`
	TXError   string  `json:"tx_error,omitempty"`
}

// Engine connects the radio's audio to two virtual devices.
type Engine struct {
	opt Options
	dev devices

	mu      sync.Mutex
	st      Status
	fifo    []frame // received, 16 kHz
	seq     uint16
	haveSeq bool
	playing bool
	fill    float64 // smoothed fill in samples
	up      *resampler
	rxMeter meter

	keyed   bool
	keyedAt time.Time
	heard   bool // sound since the key went down
	warned  bool
	down    *resampler
	out     []frame
	send    func([]byte) error
	txMeter meter
}

// devices are the two ends that the bridge itself uses, and the names of the
// other ends for the user.
type devices struct {
	play, record  string
	input, output string
}

// New prepares the virtual devices. Call Close when done.
func New(o Options) (*Engine, error) {
	d, err := setup(o)
	if err != nil {
		return nil, err
	}
	return newEngine(o, d), nil
}

func newEngine(o Options, d devices) *Engine {
	e := &Engine{opt: o, dev: d, up: newResampler(float64(radioRate) / devRate), down: newResampler(float64(devRate) / radioRate)}
	e.st.Input, e.st.Output = d.input, d.output
	e.st.RXLevel, e.st.TXLevel = -99, -99
	return e
}

// Run keeps both devices open until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, s := range []struct {
		what string
		err  *string
		run  func(context.Context) error
	}{
		{"receive audio to " + e.dev.play, &e.st.RXError, func(ctx context.Context) error { return playDevice(ctx, e.dev.play, e.pull) }},
		{"transmit audio from " + e.dev.record, &e.st.TXError, func(ctx context.Context) error { return recordDevice(ctx, e.dev.record, e.push) }},
	} {
		wg.Go(func() {
			for ctx.Err() == nil {
				e.setErr(s.err, "")
				err := s.run(ctx)
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					continue
				}
				log.Printf("%s: %v; again in 3 s", s.what, err)
				e.setErr(s.err, err.Error())
				select {
				case <-time.After(3 * time.Second):
				case <-ctx.Done():
				}
			}
		})
	}
	wg.Wait()
}

func (e *Engine) setErr(p *string, s string) {
	e.mu.Lock()
	*p = s
	e.mu.Unlock()
}

// Close removes what New made.
func (e *Engine) Close() { cleanup() }

// Status returns the present state.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.st
	s.RXLevel, s.TXLevel = e.rxMeter.level(), e.txMeter.level()
	s.BufferMS = float64(len(e.fifo)) / radioRate * 1000
	return s
}

// ---- receive ----

// Connected starts with a new session; send may be nil when it has no audio.
func (e *Engine) Connected(send func([]byte) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.send, e.haveSeq = send, false
}

// Receive takes one packet of the radio: 16 kHz stereo S16LE.
func (e *Engine) Receive(seq uint16, pcm []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.haveSeq {
		gap := int(int16(seq - e.seq))
		switch {
		case gap < 0 && gap > -maxGap: // the second copy, or too late
			return
		case gap > 0 && gap <= maxGap: // keep the time right, decoders depend on it
			e.st.Lost += gap
			e.fifo = append(e.fifo, make([]frame, gap*block)...)
		}
	}
	e.seq, e.haveSeq = seq+1, true
	g := float32(math.Pow(10, e.opt.RXGain/20)) / 32768
	for ; len(pcm) >= 4; pcm = pcm[4:] {
		f := frame{float32(int16(binary.LittleEndian.Uint16(pcm))) * g, float32(int16(binary.LittleEndian.Uint16(pcm[2:]))) * g}
		e.fifo = append(e.fifo, f)
		e.rxMeter.add(f[0])
	}
	if target := e.target(); len(e.fifo) > 3*target {
		e.fifo = append([]frame(nil), e.fifo[len(e.fifo)-target:]...)
		e.fill = float64(target)
	}
}

func (e *Engine) target() int {
	return max(2*block, int(e.opt.Buffer.Seconds()*radioRate))
}

// pull fills buf (48 kHz stereo) for the playback device.
func (e *Engine) pull(buf []int16) {
	e.mu.Lock()
	defer e.mu.Unlock()
	target := float64(e.target())
	if !e.playing {
		if float64(len(e.fifo)) < target {
			clear(buf)
			return
		}
		e.fifo = e.fifo[len(e.fifo)-int(target):] // no more delay than asked for
		e.playing, e.fill = true, target
		e.up.reset()
	}
	// The radio's clock and the computer's differ by some ppm. Follow the fill of
	// the buffer very slowly, so that it neither runs dry nor grows.
	n := len(buf) / 2
	e.fill += (float64(len(e.fifo)) - e.fill) * math.Min(1, float64(n)/devRate/10)
	corr := math.Max(-maxDrift, math.Min(maxDrift, (e.fill-target)/radioRate*0.002))
	e.up.step = float64(radioRate) / devRate * (1 + corr)
	e.st.DriftPPM = corr * 1e6
	for i := 0; i < n; {
		f, ok := e.up.next()
		if ok {
			buf[2*i], buf[2*i+1] = toInt16(f[0]), toInt16(f[1])
			i++
			continue
		}
		if len(e.fifo) == 0 {
			clear(buf[2*i:])
			e.playing = false
			e.st.Underruns++
			return
		}
		k := min(block, len(e.fifo))
		e.up.write(e.fifo[:k])
		e.fifo = e.fifo[k:]
	}
}

// ---- transmit ----

// SetKeyed opens and closes the way to the radio. Sound from the program goes
// out only while PTT is on.
func (e *Engine) SetKeyed(on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if on && !e.keyed {
		e.down.reset()
		e.out = e.out[:0]
		e.keyedAt, e.heard, e.warned, e.st.Clipped = time.Now(), false, false, false
	}
	e.keyed = on
}

// push takes buf (48 kHz stereo) from the recording device.
func (e *Engine) push(buf []int16) {
	e.mu.Lock()
	g := float32(math.Pow(10, e.opt.TXGain/20)) / 32768
	in := make([]frame, len(buf)/2)
	for i := range in {
		v := (float32(buf[2*i]) + float32(buf[2*i+1])) / 2 * g
		in[i] = frame{v, v}
		e.txMeter.add(v)
		if v > 1 || v < -1 {
			e.st.Clipped = true
		}
	}
	if !e.keyed || e.send == nil {
		e.mu.Unlock()
		return
	}
	if e.txMeter.level() > quiet {
		e.heard = true
	} else if !e.heard && !e.warned && time.Since(e.keyedAt) > 3*time.Second {
		e.warned = true
		log.Printf("transmitting without sound: is the program's output set to %q? (macOS: also allow the terminal to use the microphone)", e.dev.output)
	}
	e.down.write(in)
	for {
		f, ok := e.down.next()
		if !ok {
			break
		}
		e.out = append(e.out, f)
	}
	var packets [][]byte
	for len(e.out) >= block {
		p := make([]byte, 0, 4*block)
		for _, f := range e.out[:block] {
			p = binary.LittleEndian.AppendUint16(p, uint16(toInt16(f[0])))
			p = binary.LittleEndian.AppendUint16(p, uint16(toInt16(f[1])))
		}
		packets = append(packets, p)
		e.out = e.out[:copy(e.out, e.out[block:])]
	}
	send := e.send
	e.mu.Unlock()
	for _, p := range packets {
		if err := send(p); err != nil {
			return // the session notices by itself
		}
	}
}

func toInt16(v float32) int16 {
	return int16(math.Max(-32768, math.Min(32767, math.Round(float64(v)*32768))))
}

// meter measures the RMS level over blocks of 4096 samples.
type meter struct {
	sum  float64
	n    int
	last float64
	at   time.Time
}

func (m *meter) add(v float32) {
	m.sum += float64(v) * float64(v)
	if m.n++; m.n == 4096 {
		m.last, m.at = -99, time.Now()
		if m.sum > 0 {
			m.last = math.Max(-99, 10*math.Log10(m.sum/float64(m.n)))
		}
		m.sum, m.n = 0, 0
	}
}

func (m *meter) level() float64 {
	if time.Since(m.at) > 2*time.Second {
		return -99
	}
	return m.last
}
