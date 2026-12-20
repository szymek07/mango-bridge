// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRadio answers like an FT-710 and records what it got.
type fakeRadio struct {
	mu   sync.Mutex
	got  []string
	st   map[string]string
	b    *Broker
	keys bool
}

func (f *fakeRadio) send(cmd string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, cmd)
	body := strings.TrimSuffix(cmd, ";")
	for _, k := range []string{"FA", "FB", "MD0", "MD1", "FT", "TX", "PC"} {
		if body == k {
			go f.b.Reply(k + f.st[k] + ";")
			return nil
		}
		if strings.HasPrefix(body, k) && k != "TX" {
			f.st[k] = body[len(k):]
			return nil
		}
	}
	return nil
}

func (f *fakeRadio) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

func startRigctld(t *testing.T) (*fakeRadio, *Broker, func(string) string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := NewBroker(Options{AllowTX: true, MaxTX: time.Minute})
	go b.Run(ctx)
	f := &fakeRadio{b: b, st: map[string]string{"FA": "014074000", "FB": "014075000", "MD0": "C", "MD1": "2", "FT": "0", "TX": "0", "PC": "050"}}
	b.Connected(f.send)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go ServeRigctld(ctx, l, b, false)
	// a new connection for every command, as WaveLogGate does
	ask := func(cmd string) string {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		c.Write([]byte(cmd + "\n"))
		c.(*net.TCPConn).CloseWrite()
		var out strings.Builder
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			out.WriteString(sc.Text() + "\n")
		}
		return out.String()
	}
	return f, b, ask
}

func TestRigctldReads(t *testing.T) {
	_, _, ask := startRigctld(t)
	for _, c := range []struct{ cmd, want string }{
		{"f", "14074000\n"},
		{"\\get_freq", "14074000\n"},
		{"m", "PKTUSB\n3000\n"},
		{"s", "0\nVFOA\n"},
		{"i", "14075000\n"},
		{"x", "USB\n3000\n"},
		{"t", "0\n"},
		{"v", "VFOA\n"},
		{"l RFPOWER", "0.500000\n"},
		{"\\power2mW 0.5 14074000 PKTUSB", "50000\n"},
		{"u SATMODE", "0\n"},
		{"\\chk_vfo", "0\n"},
		{"M ? 0", modeNames + "\nRPRT 0\n"},
		{"l SWR", "RPRT -11\n"},
		{"+f", "RPRT -4\n"},
		{"zz", "RPRT -4\n"},
	} {
		if got := ask(c.cmd); got != c.want {
			t.Errorf("%q: got %q, want %q", c.cmd, got, c.want)
		}
	}
}

func TestRigctldDumpState(t *testing.T) {
	_, _, ask := startRigctld(t)
	got := ask("\\dump_state")
	if !strings.HasPrefix(got, "1\n2\n0\n") || !strings.Contains(got, "ptt_type=0x0\n") || !strings.HasSuffix(got, "\ndone\n") {
		t.Errorf("got %q", got)
	}
}

func TestRigctldSets(t *testing.T) {
	f, _, ask := startRigctld(t)
	for _, c := range []struct{ cmd, want, cat string }{
		{"F 7074000", "RPRT 0\n", "FA007074000;"},
		{"F 7074000.0", "RPRT 0\n", "FA007074000;"},
		{"M PKTUSB -1", "RPRT 0\n", "MD0C;"},
		{"M FT8 -1", "RPRT 0\n", "MD0C;"},
		{"M CW-U -1", "RPRT 0\n", "MD03;"},
		{"M SSB -1", "RPRT 0\n", "MD01;"}, // below 10 MHz after the F above
		{"I 7075000", "RPRT 0\n", "FB007075000;"},
		{"S 1 VFOB", "RPRT 0\n", "FT1;"},
		{"F 100000000", "RPRT -1\n", ""},
		{"M NOPE -1", "RPRT -1\n", ""},
	} {
		before := len(f.sent())
		if got := ask(c.cmd); got != c.want {
			t.Errorf("%q: got %q, want %q", c.cmd, got, c.want)
		}
		time.Sleep(50 * time.Millisecond)
		s := f.sent()[before:]
		if c.cat == "" && len(s) > 0 || c.cat != "" && (len(s) == 0 || s[len(s)-1] != c.cat) {
			t.Errorf("%q: the radio got %q, want %q", c.cmd, s, c.cat)
		}
	}
}

func TestRigctldNeverKeys(t *testing.T) {
	f, _, ask := startRigctld(t)
	for _, cmd := range []string{"T 1", "\\set_ptt 1", "L RFPOWER 1", "U TUNER 1"} {
		if got := ask(cmd); got != "RPRT -11\n" {
			t.Errorf("%q: got %q", cmd, got)
		}
	}
	for _, s := range f.sent() {
		if isKey(strings.ToUpper(s)) || strings.HasPrefix(s, "PC0") || strings.HasPrefix(s, "PC1") {
			t.Errorf("the radio got %q", s)
		}
	}
}

func TestRigctldNoQSYWhileTransmitting(t *testing.T) {
	f, b, ask := startRigctld(t)
	c := b.Add("wsjtx")
	b.Command(c, "TX1;")
	time.Sleep(50 * time.Millisecond)
	if got := ask("F 7074000"); got != "RPRT -9\n" {
		t.Errorf("got %q", got)
	}
	for _, s := range f.sent() {
		if strings.HasPrefix(s, "FA0") {
			t.Errorf("the radio got %q", s)
		}
	}
	b.Command(c, "TX0;")
	time.Sleep(50 * time.Millisecond)
	if got := ask("F 7074000"); got != "RPRT 0\n" {
		t.Errorf("after TX0: got %q", got)
	}
}

func TestRigctldNotConnected(t *testing.T) {
	_, b, ask := startRigctld(t)
	b.Disconnected()
	time.Sleep(20 * time.Millisecond)
	if got := ask("F 7074000"); got != "RPRT -5\n" {
		t.Errorf("set: got %q", got)
	}
	if got := ask("f"); got != "RPRT -5\n" {
		t.Errorf("get: got %q", got)
	}
}
