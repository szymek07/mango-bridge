// SPDX-License-Identifier: GPL-3.0-or-later

package audio

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

// purity returns the level of a sine of frequency f in x, and of the rest, in dB.
func purity(x []float64, f, rate float64) (tone, rest float64) {
	var c, s, p float64
	for i, v := range x {
		a := 2 * math.Pi * f * float64(i) / rate
		c += v * math.Cos(a)
		s += v * math.Sin(a)
		p += v * v
	}
	n := float64(len(x))
	t := 2 * (c*c + s*s) / n / n
	return 10 * math.Log10(2*t), 10 * math.Log10(math.Max(1e-20, p/n-t)/t)
}

func TestResampler(t *testing.T) {
	for _, c := range []struct{ in, out, f float64 }{{16000, 48000, 1500}, {16000, 48000, 5000}, {48000, 16000, 1500}, {48000, 16000, 5000}} {
		r := newResampler(c.in / c.out)
		for i := range int(c.in) {
			v := float32(math.Sin(2 * math.Pi * c.f * float64(i) / c.in))
			r.write([]frame{{v, v}})
		}
		var out []float64
		for f, ok := r.next(); ok; f, ok = r.next() {
			out = append(out, float64(f[0]))
		}
		n := int(c.out / 2) // whole periods, without the start
		tone, rest := purity(out[len(out)-n-500:len(out)-500], c.f, c.out)
		if math.Abs(tone) > 0.1 || rest > -70 {
			t.Errorf("%v: tone %.2f dB, rest %.1f dB", c, tone, rest)
		}
	}
	r := newResampler(3) // 12 kHz must not fold down to 4 kHz
	peak := 0.0
	for i := range 48000 {
		r.write([]frame{{float32(math.Sin(2 * math.Pi * 12000 * float64(i) / 48000))}})
		for f, ok := r.next(); ok; f, ok = r.next() {
			if i > 1000 {
				peak = math.Max(peak, math.Abs(float64(f[0])))
			}
		}
	}
	if peak > 0.001 {
		t.Errorf("alias at %.1f dB", 20*math.Log10(peak))
	}
}

func packet(n int, f float64) []byte {
	var p []byte
	for i := range block {
		v := uint16(int16(8000 * math.Sin(2*math.Pi*f*float64(n*block+i)/radioRate)))
		p = binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint16(p, v), v)
	}
	return p
}

func TestReceiveFollowsTheRadioClock(t *testing.T) {
	for _, ppm := range []float64{-100, 100} {
		e := newEngine(Options{Buffer: 200 * time.Millisecond}, devices{})
		buf := make([]int16, 2*480)
		due := 0.0
		n := 0
		for range 100 * 1200 { // 20 minutes
			for due += 1 + ppm*1e-6; due >= 1; due-- {
				e.Receive(uint16(n), make([]byte, 4*block))
				n++
			}
			e.pull(buf)
		}
		if e.st.Underruns != 0 {
			t.Errorf("%+.0f ppm: %d underruns", ppm, e.st.Underruns)
		}
		if fill := e.Status().BufferMS; fill < 100 || fill > 300 {
			t.Errorf("%+.0f ppm: buffer at %.0f ms", ppm, fill)
		}
	}
}

func TestReceiveLossAndCopies(t *testing.T) {
	e := newEngine(Options{Buffer: 50 * time.Millisecond}, devices{})
	for _, seq := range []uint16{65534, 65534, 65535, 65535, 2, 1, 2, 3} { // 0 and 1 lost (1 late), every other twice
		e.Receive(seq, packet(0, 1000))
	}
	if len(e.fifo) != 6*block || e.st.Lost != 2 {
		t.Errorf("%d samples, %d lost", len(e.fifo), e.st.Lost)
	}
}

func TestTransmitOnlyWhileKeyed(t *testing.T) {
	e := newEngine(Options{}, devices{})
	var got []float64
	e.Connected(func(p []byte) error {
		if len(p) != 640 {
			t.Fatalf("packet of %d bytes", len(p))
		}
		for ; len(p) > 0; p = p[4:] {
			got = append(got, float64(int16(binary.LittleEndian.Uint16(p)))/16384)
		}
		return nil
	})
	i := 0
	second := func() {
		for range 100 {
			b := make([]int16, 2*480)
			for k := range 480 {
				b[2*k] = int16(16384 * math.Sin(2*math.Pi*1500*float64(i)/devRate))
				b[2*k+1] = b[2*k]
				i++
			}
			e.push(b)
		}
	}
	second()
	if len(got) != 0 {
		t.Fatal("sound went out without PTT")
	}
	e.SetKeyed(true)
	second()
	e.SetKeyed(false)
	n := len(got)
	second()
	if n < 15000 || len(got) != n {
		t.Fatalf("%d samples while keyed, %d after", n, len(got)-n)
	}
	if tone, rest := purity(got[n-8000:], 1500, radioRate); math.Abs(tone) > 0.1 || rest > -65 {
		t.Errorf("tone %.2f dB, rest %.1f dB", tone, rest)
	}
}

func TestPick(t *testing.T) {
	cables := []cable{{"CABLE Input", "CABLE Output"}, {"CABLE-A Input", "CABLE-A Output"}}
	one := []Device{{"0", "Speakers (Realtek)", true}, {"1", "CABLE Input (VB-Audio Virtual C", true},
		{"0", "Microphone", false}, {"1", "CABLE Output (VB-Audio Virtual ", false}}
	two := append([]Device{{"2", "CABLE-A Input (VB-Audio Virtual", true}, {"2", "CABLE-A Output (VB-Audio Virtua", false}}, one...)
	if _, err := pick(one, cables, Options{}, ""); err == nil {
		t.Error("one cable was enough for both directions")
	}
	if _, err := pick(two, cables, Options{RXDevice: "CABLE Input", TXDevice: "CABLE Output"}, ""); err == nil {
		t.Error("the same cable was accepted twice")
	}
	d, err := pick(two, cables, Options{}, "")
	if err != nil || d.play != "1" || d.record != "2" || d.output != "CABLE-A Input (VB-Audio Virtual" {
		t.Errorf("%+v %v", d, err)
	}
	d, err = pick(two, cables, Options{TXDevice: "CABLE Output"}, "")
	if err != nil || d.play != "2" || d.record != "1" {
		t.Errorf("reserved: %+v %v", d, err)
	}
}
