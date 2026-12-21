// SPDX-License-Identifier: GPL-3.0-or-later

package scu

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	healthEvery = time.Second     // the server unkeys after 2 s of silence
	deadAfter   = 5 * time.Second // nothing received for this long: reconnect
	maxReply    = 4096            // longest CAT reply that is put together
)

// ErrLogin means that the login was not answered. The unit does not say why.
var ErrLogin = errors.New("no answer to the login: wrong address, user or password, or the unit is off")

// ErrTakenOver means that the unit closed its ports to this client, as the
// SCU-LAN10 does when another client logs in, and as a restarting
// mango-remote does. mango-remote that another client took goes silent.
var ErrTakenOver = errors.New("the unit closed its ports to this client (another client took over, or it restarted)")

// Config describes the unit to connect to.
type Config struct {
	Host     string
	Port     int // control port; CAT and audio are the next two
	User     string
	Password string
	Baud     int // CAT-1 RATE of the radio
	Audio    bool
}

// Session is one login. Use Dial, then Run.
type Session struct {
	cfg     Config
	conns   [3]*net.UDPConn
	rx      chan packet
	sid     uint32
	counter atomic.Uint32
	mu      sync.Mutex // CAT command numbers in sending order
	catID   uint16
	txSeq   uint16 // SendAudio only
	audio   bool
	refused atomic.Bool // the unit answered with "port unreachable"
}

type packet struct {
	port     int
	dev, mid uint16
	payload  []byte
}

// Dial logs in and opens the CAT and audio channels. A login takes the unit over from any
// other client.
func Dial(ctx context.Context, cfg Config) (*Session, error) {
	if len(cfg.User) > 31 || len(cfg.Password) > 31 {
		return nil, errors.New("user and password can have at most 31 characters")
	}
	s := &Session{cfg: cfg, rx: make(chan packet, 256)}
	var d net.Dialer
	for i := range s.conns {
		c, err := d.DialContext(ctx, "udp4", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port+i)))
		if err != nil {
			s.closeConns()
			return nil, err
		}
		s.conns[i] = c.(*net.UDPConn)
		s.conns[i].SetReadBuffer(1 << 18)
	}
	for i, c := range s.conns {
		go s.read(i, c)
	}
	if err := s.setup(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) read(port int, c *net.UDPConn) {
	buf := make([]byte, 17000)
	for {
		n, err := c.Read(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil { // such as ICMP port unreachable: the timeouts decide
			if errors.Is(err, syscall.ECONNREFUSED) {
				s.refused.Store(true)
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		dev, mid, p, err := decode(buf[:n])
		if err != nil {
			continue
		}
		select {
		case s.rx <- packet{port, dev, mid, p}:
		default: // nobody reads any more
		}
	}
}

func (s *Session) send(port int, dev, mid uint16, payload []byte) error {
	_, err := s.conns[port].Write(encode(s.counter.Add(1), dev, mid, payload))
	return err
}

// request sends a message that starts with the session id.
func (s *Session) request(port int, dev, mid uint16, body []byte) error {
	return s.send(port, dev, mid, append(binary.LittleEndian.AppendUint32(nil, s.sid), body...))
}

func (s *Session) expect(ctx context.Context, port int, dev, mid uint16, wait time.Duration) ([]byte, bool) {
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select {
		case p := <-s.rx:
			if p.port == port && p.dev == dev && p.mid == mid|midAck {
				return p.payload, true
			}
		case <-t.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

func (s *Session) setup(ctx context.Context) error {
	for range 5 { // blind, as Yaesu's software and POTACAT do
		s.request(portCtrl, devCtrl, midHealth, nil)
	}
	login := make([]byte, 2+33+33)
	login[0] = 1
	copy(login[2:], s.cfg.User)
	copy(login[35:], s.cfg.Password)
	if err := s.send(portCtrl, devCtrl, midLogin, login); err != nil {
		return err
	}
	p, ok := s.expect(ctx, portCtrl, devCtrl, midLogin, 3*time.Second)
	if !ok {
		return ErrLogin
	}
	if len(p) < 8 {
		return fmt.Errorf("login answer of %d bytes", len(p))
	}
	if r := binary.LittleEndian.Uint32(p[4:]); r != 0 {
		return fmt.Errorf("login rejected (result %d)", r)
	}
	s.sid = binary.LittleEndian.Uint32(p)

	open := binary.LittleEndian.AppendUint16(nil, uint16(s.cfg.Port+portCAT))
	open = binary.LittleEndian.AppendUint32(open, uint32(s.cfg.Baud))
	if err := s.step(ctx, portCtrl, devCAT, midOpen, open, "opening CAT"); err != nil {
		return err
	}
	if err := s.step(ctx, portCAT, devCAT, midConnect, nil, "connecting CAT"); err != nil {
		return err
	}
	if !s.cfg.Audio {
		return nil
	}
	open = binary.LittleEndian.AppendUint16(nil, uint16(s.cfg.Port+portAudio))
	err := s.step(ctx, portCtrl, devAudio, midOpen, open, "opening audio")
	if err == nil {
		err = s.step(ctx, portAudio, devAudio, midConnect, nil, "connecting audio")
	}
	if err != nil {
		return err
	}
	s.audio = true
	return s.SendAudio(nil) // an empty packet starts the stream
}

// step sends a setup request until it is answered. mango-remote ignores a
// repeat within one second.
func (s *Session) step(ctx context.Context, port int, dev, mid uint16, body []byte, what string) error {
	for range 3 {
		if err := s.request(port, dev, mid, body); err != nil {
			return err
		}
		if p, ok := s.expect(ctx, port, dev, mid, 1200*time.Millisecond); ok {
			if len(p) >= 4 && binary.LittleEndian.Uint32(p) != 0 {
				return fmt.Errorf("%s failed (result %d)", what, binary.LittleEndian.Uint32(p))
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("%s: no answer", what)
}

// SendCAT sends one command. It goes out twice with the same number, so one lost
// datagram does no harm (the server runs it once).
func (s *Session) SendCAT(cmd string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.catID++
	body := binary.LittleEndian.AppendUint16(nil, s.catID)
	body = append(append(body, 0, 0), cmd...)
	err := s.request(portCAT, devCAT, midData, body)
	if err2 := s.request(portCAT, devCAT, midData, body); err2 == nil {
		return nil
	}
	return err
}

// SendAudio sends 10 ms of sound for the transmitter: 16 kHz stereo S16LE, twice
// with the same number. It must not be called from two goroutines at once.
func (s *Session) SendAudio(pcm []byte) error {
	le := binary.LittleEndian
	b := make([]byte, 24, 24+len(pcm))
	le.PutUint16(b[0:], s.txSeq)
	b[2], b[3] = 1, 2 // S16LE, stereo
	le.PutUint32(b[4:], 16000)
	b[8] = 1 // every packet comes twice
	le.PutUint16(b[16:], 2000)
	le.PutUint16(b[18:], 2000)
	b[20], b[21] = 100, 100
	le.PutUint16(b[22:], uint16(len(pcm)))
	b = append(b, pcm...)
	s.txSeq++
	s.request(portAudio, devAudio, midData, b)
	return s.request(portAudio, devAudio, midData, b)
}

// parseAudio checks a received audio packet.
func parseAudio(p []byte) (seq uint16, pcm []byte, err error) {
	le := binary.LittleEndian
	if len(p) < 24 {
		return 0, nil, fmt.Errorf("audio packet of %d bytes", len(p))
	}
	pcm = p[24:]
	if n := int(le.Uint16(p[22:])); n < len(pcm) {
		pcm = pcm[:n]
	}
	if p[2] != 1 || p[3] != 2 || le.Uint32(p[4:]) != 16000 {
		return 0, nil, fmt.Errorf("audio format %d, %d channels, %d Hz is not supported", p[2], p[3], le.Uint32(p[4:]))
	}
	return le.Uint16(p), pcm, nil
}

// Run keeps the session alive and passes on every CAT reply and audio packet,
// until the unit goes silent (an error) or ctx ends (nil).
func (s *Session) Run(ctx context.Context, reply func(string), audio func(uint16, []byte)) error {
	tick := time.NewTicker(healthEvery)
	defer tick.Stop()
	last := time.Now()
	lastID, haveID := uint16(0), false
	badAudio := false
	var part strings.Builder
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if time.Since(last) > deadAfter {
				if s.refused.Load() {
					return ErrTakenOver
				}
				return fmt.Errorf("nothing received for %.0f s (network, unit, or another client took over)", deadAfter.Seconds())
			}
			s.request(portCtrl, devCtrl, midHealth, nil)
			s.request(portCAT, devCAT, midHealth, nil)
			if s.audio {
				s.request(portAudio, devAudio, midHealth, nil)
			}
		case p := <-s.rx:
			last = time.Now()
			s.refused.Store(false)
			if p.port == portAudio && p.mid == midData|midAck && audio != nil {
				seq, pcm, err := parseAudio(p.payload)
				if err == nil {
					audio(seq, pcm)
				} else if !badAudio {
					badAudio = true
					log.Print(err)
				}
				continue
			}
			if p.port != portCAT || p.dev != devCAT || p.mid != midData|midAck || len(p.payload) < 4 {
				continue
			}
			id := binary.LittleEndian.Uint16(p.payload)
			if haveID && id == lastID { // every reply comes twice
				continue
			}
			lastID, haveID = id, true
			for _, b := range p.payload[4:] {
				if part.Len() == 0 && (b == 0 || b == '\r' || b == '\n') {
					continue
				}
				part.WriteByte(b)
				if b == ';' {
					reply(part.String())
					part.Reset()
				} else if part.Len() > maxReply {
					log.Printf("CAT reply without an end dropped")
					part.Reset()
				}
			}
		}
	}
}

// Close logs out and closes the sockets.
func (s *Session) Close() {
	if s.sid != 0 {
		b := append([]byte{1}, binary.LittleEndian.AppendUint32(nil, s.sid)...)
		s.send(portCtrl, devCtrl, midLogout, append(b, 0, 0, 0, 0))
		s.sid = 0
	}
	s.closeConns()
}

func (s *Session) closeConns() {
	for _, c := range s.conns {
		if c != nil {
			c.Close()
		}
	}
}
