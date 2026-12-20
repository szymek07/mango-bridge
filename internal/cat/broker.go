// SPDX-License-Identifier: GPL-3.0-or-later

// Package cat shares one radio's CAT line between several local programs.
package cat

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	replyWait   = 2 * time.Second         // a reply later than this is not matched any more
	gateWait    = 150 * time.Millisecond  // how long others wait for one client's reply
	confirmWait = 1500 * time.Millisecond // mango-remote may check for 0.8 s before it keys
	tickEvery   = 20 * time.Millisecond
	maxQueue    = 256
)

// Options of a Broker.
type Options struct {
	AllowTX bool
	MaxTX   time.Duration
	Verbose bool
	OnKey   func(bool) // PTT changes, as seen from here; may be nil
}

// Broker owns all CAT state; everything runs in the goroutine of Run.
type Broker struct {
	opt     Options
	calls   chan func()
	done    chan struct{}
	clients map[*Client]bool
	radio   func(string) error // nil while not connected
	queue   []item
	pending []sent
	gate    *Client // others wait for its reply...
	gateEnd time.Time

	keyed     *Client // holds PTT
	keyedAt   time.Time
	confirmAt time.Time

	freq int    // last seen, Hz
	mode string // last seen, the radio's code
}

// Info is a snapshot for the status page.
type Info struct {
	Connected bool     `json:"connected"`
	AllowTX   bool     `json:"allow_tx"`
	Keyed     string   `json:"keyed"` // who transmits
	Freq      int      `json:"freq"`
	Mode      string   `json:"mode"`
	Programs  []string `json:"programs"`
}

// Client is one connected program.
type Client struct {
	name string
	out  chan string
	ai   bool
}

type item struct {
	c   *Client
	cmd string
}

type sent struct {
	c   *Client // nil: the broker's own query
	key string  // command without ';'
	at  time.Time
}

func NewBroker(o Options) *Broker {
	return &Broker{opt: o, calls: make(chan func(), 256), done: make(chan struct{}), clients: map[*Client]bool{}}
}

// Run works until ctx ends, then releases PTT.
func (b *Broker) Run(ctx context.Context) {
	defer close(b.done)
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		select {
		case f := <-b.calls:
			f()
		case <-t.C:
			b.tick(time.Now())
		case <-ctx.Done():
			if b.keyed != nil {
				b.unkey("the bridge is stopping")
			}
			for c := range b.clients {
				close(c.out)
			}
			b.clients = nil
			return
		}
	}
}

// Done is closed when Run has ended and PTT is released.
func (b *Broker) Done() <-chan struct{} { return b.done }

// do runs f in the broker's goroutine, or not at all once that has ended.
func (b *Broker) do(f func()) {
	select {
	case b.calls <- f:
	case <-b.done:
	}
}

// Connected starts using a new connection to the radio. Whatever was keyed
// before is released and never keyed again by itself.
func (b *Broker) Connected(send func(string) error) {
	b.do(func() {
		b.reset()
		b.radio = send
		b.syncAI()
		b.transmit("TX0;")
	})
}

// Disconnected forgets the connection.
func (b *Broker) Disconnected() {
	b.do(func() {
		if b.keyed != nil {
			log.Printf("PTT: connection lost while %s was transmitting; not keyed again after a reconnect", b.keyed.name)
		}
		b.reset()
		b.radio = nil
	})
}

func (b *Broker) reset() {
	b.setKeyed(nil)
	b.queue, b.pending, b.gate = nil, nil, nil
	b.confirmAt = time.Time{}
}

// Reply takes one reply from the radio, with its ';'.
func (b *Broker) Reply(r string) { b.do(func() { b.onReply(r, time.Now()) }) }

// Add registers a program; its replies arrive on the returned client's channel.
func (b *Broker) Add(name string) *Client {
	c := &Client{name: name, out: make(chan string, 256)}
	b.do(func() { b.clients[c] = true })
	return c
}

// Remove forgets a program and releases PTT if it held it.
func (b *Broker) Remove(c *Client) { b.do(func() { b.remove(c) }) }

func (b *Broker) remove(c *Client) {
	if !b.clients[c] {
		return
	}
	delete(b.clients, c)
	close(c.out)
	b.dropQueued(func(i item) bool { return i.c == c })
	if b.gate == c {
		b.gate = nil
	}
	if b.keyed == c {
		b.unkey(c.name + " disconnected while transmitting")
	}
	if c.ai {
		b.syncAI()
	}
}

// Command takes one command from a program, with its ';'.
func (b *Broker) Command(c *Client, cmd string) { b.do(func() { b.onCommand(c, cmd) }) }

func (b *Broker) onCommand(c *Client, cmd string) {
	if !b.clients[c] || b.radio == nil {
		return // no answer: the program sees a timeout, as with a radio that is off
	}
	up := strings.ToUpper(cmd)
	switch {
	case up == "AI;":
		b.answer(c, map[bool]string{false: "AI0;", true: "AI1;"}[c.ai])
		return
	case strings.HasPrefix(up, "AI"): // one switch in the radio, so kept per program here
		c.ai = up != "AI0;"
		b.syncAI()
		return
	case isUnkey(up):
		// at once, and nothing that was waiting may key the radio after it
		b.dropQueued(func(i item) bool { return isKey(strings.ToUpper(i.cmd)) })
		if b.keyed != nil {
			log.Printf("PTT off (%s) after %.1f s", c.name, time.Since(b.keyedAt).Seconds())
			b.setKeyed(nil)
		}
		b.transmit(cmd)
		return
	}
	if len(b.queue) >= maxQueue {
		log.Printf("%s sends faster than the radio answers: %s dropped", c.name, cmd)
		return
	}
	b.queue = append(b.queue, item{c, cmd})
	b.pump(time.Now())
}

// pump sends what may go out now.
func (b *Broker) pump(now time.Time) {
	for len(b.queue) > 0 {
		it := b.queue[0]
		if b.gate != nil && b.gate != it.c && now.Before(b.gateEnd) {
			return
		}
		b.queue = b.queue[1:]
		up := strings.ToUpper(it.cmd)
		if isKey(up) {
			if !b.opt.AllowTX {
				log.Printf("%s from %s refused: transmitting is off (start with --allow-tx)", it.cmd, it.c.name)
				b.answer(it.c, "?;")
				continue
			}
			if b.keyed != nil && b.keyed != it.c {
				log.Printf("%s from %s refused: %s is transmitting", it.cmd, it.c.name, b.keyed.name)
				b.answer(it.c, "?;")
				continue
			}
			if isPTT(up) && b.keyed == nil {
				b.setKeyed(it.c)
				b.keyedAt, b.confirmAt = now, now.Add(confirmWait)
				log.Printf("PTT on (%s)", it.c.name)
			}
		}
		b.pending = append(b.pending, sent{it.c, strings.TrimSuffix(up, ";"), now})
		b.gate, b.gateEnd = it.c, now.Add(gateWait)
		b.transmit(it.cmd)
	}
}

func (b *Broker) onReply(r string, now time.Time) {
	if b.opt.Verbose {
		log.Printf("CAT < %s", r)
	}
	b.note(r)
	b.expire(now)
	// Replies carry no address. The radio works in order, so this one belongs to
	// the first command that it extends: "FA" -> "FA014074000". A set command
	// never matches, its text is as long as the reply.
	body, hit := strings.TrimSuffix(r, ";"), -1
	if r == "?;" {
		hit = len(b.pending) - 1
	} else {
		for i, p := range b.pending {
			if len(body) > len(p.key) && strings.HasPrefix(body, p.key) {
				hit = i
				break
			}
		}
	}
	var to *Client
	if hit >= 0 {
		to = b.pending[hit].c
		own := to == nil
		b.pending = b.pending[hit+1:] // what went out before it is done as well
		if b.gate == to {
			b.gate = nil
		}
		if own && body == "TX0" && b.keyed != nil {
			b.unkey("the radio does not transmit; mango-remote refused it? (tuner, band plan, SWR, allow_tx: see its log)")
		}
		if to != nil {
			b.answer(to, r)
		}
	}
	for c := range b.clients { // auto information
		if c.ai && c != to && r != "?;" {
			b.answer(c, r)
		}
	}
	b.pump(now)
}

func (b *Broker) tick(now time.Time) {
	b.expire(now)
	if b.keyed != nil {
		if now.Sub(b.keyedAt) > b.opt.MaxTX {
			b.unkey("longer than --max-tx")
		} else if !b.confirmAt.IsZero() && now.After(b.confirmAt) && b.radio != nil {
			b.confirmAt = time.Time{}
			b.pending = append(b.pending, sent{nil, "TX", now})
			b.transmit("TX;")
		}
	}
	if b.radio != nil {
		b.pump(now)
	}
}

func (b *Broker) setKeyed(c *Client) {
	if b.opt.OnKey != nil && (c != nil) != (b.keyed != nil) {
		b.opt.OnKey(c != nil)
	}
	b.keyed = c
}

// note remembers frequency and mode for the status page.
func (b *Broker) note(r string) {
	if f, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r, "FA"), ";")); err == nil && strings.HasPrefix(r, "FA") {
		b.freq = f
	}
	if len(r) == 5 && strings.HasPrefix(r, "MD0") {
		b.mode = r[3:4]
	}
}

// Info returns the present state.
func (b *Broker) Info() Info {
	ch := make(chan Info, 1)
	b.do(func() {
		i := Info{Connected: b.radio != nil, AllowTX: b.opt.AllowTX, Freq: b.freq, Mode: b.mode, Programs: []string{}}
		if b.keyed != nil {
			i.Keyed = b.keyed.name
		}
		for c := range b.clients {
			i.Programs = append(i.Programs, c.name)
		}
		slices.Sort(i.Programs)
		ch <- i
	})
	select {
	case i := <-ch:
		return i
	case <-b.done:
		return Info{}
	}
}

// Unkey stops whatever was keyed through the bridge, and sends TX0; in any case.
func (b *Broker) Unkey(why string) { b.do(func() { b.unkey(why) }) }

func (b *Broker) unkey(why string) {
	log.Printf("PTT off: %s", why)
	b.setKeyed(nil)
	b.dropQueued(func(i item) bool { return isKey(strings.ToUpper(i.cmd)) })
	b.transmit("TX0;")
}

func (b *Broker) expire(now time.Time) {
	for len(b.pending) > 0 && now.Sub(b.pending[0].at) > replyWait {
		b.pending = b.pending[1:]
	}
}

func (b *Broker) dropQueued(drop func(item) bool) {
	keep := b.queue[:0]
	for _, i := range b.queue {
		if !drop(i) {
			keep = append(keep, i)
		}
	}
	b.queue = keep
}

// syncAI switches auto information on while any program wants it.
func (b *Broker) syncAI() {
	cmd := "AI0;"
	for c := range b.clients {
		if c.ai {
			cmd = "AI1;"
		}
	}
	b.transmit(cmd)
}

func (b *Broker) transmit(cmd string) {
	if b.radio == nil {
		return
	}
	if b.opt.Verbose {
		log.Printf("CAT > %s", cmd)
	}
	if err := b.radio(cmd); err != nil {
		log.Printf("CAT %s not sent: %v", cmd, err)
	}
}

func (b *Broker) answer(c *Client, r string) {
	if !b.clients[c] {
		return
	}
	select {
	case c.out <- r:
	default:
		log.Printf("%s does not read its replies: %s dropped", c.name, r)
	}
}

func isPTT(up string) bool {
	return up == "TX1;" || up == "TX2;" || up == "MX1;"
}

// isKey reports whether a command makes the radio transmit: PTT, CW messages
// and the tuner.
func isKey(up string) bool {
	return isPTT(up) || strings.HasPrefix(up, "TX1") || strings.HasPrefix(up, "TX2") || strings.HasPrefix(up, "MX1") ||
		strings.HasPrefix(up, "KY") || strings.HasPrefix(up, "AC002") || strings.HasPrefix(up, "AC003")
}

func isUnkey(up string) bool { return strings.HasPrefix(up, "TX0") || strings.HasPrefix(up, "MX0") }
