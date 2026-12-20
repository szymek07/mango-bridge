// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"slices"
	"testing"
	"time"
)

// The tests call the handlers directly, without Run, so time is under control.
type rig struct {
	*Broker
	got []string
}

func newRig(tx bool) *rig {
	r := &rig{Broker: NewBroker(Options{AllowTX: tx, MaxTX: 90 * time.Second})}
	r.radio = func(s string) error { r.got = append(r.got, s); return nil }
	return r
}

func (r *rig) client(name string) *Client {
	c := &Client{name: name, out: make(chan string, 16)}
	r.clients[c] = true
	return c
}

func read(c *Client) (out []string) {
	for {
		select {
		case s := <-c.out:
			out = append(out, s)
		default:
			return out
		}
	}
}

func want(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

func TestRepliesGoToTheAsker(t *testing.T) {
	r := newRig(false)
	a, b := r.client("a"), r.client("b")
	r.onCommand(a, "FA;")
	r.onCommand(b, "FA;")
	r.onCommand(b, "MD0;")
	want(t, "b waits for a's reply", r.got, "FA;")
	r.onReply("FA014074000;", time.Now())
	want(t, "then b goes", r.got, "FA;", "FA;", "MD0;")
	r.onReply("FA014074000;", time.Now())
	r.onReply("MD0C;", time.Now())
	want(t, "a", read(a), "FA014074000;")
	want(t, "b", read(b), "FA014074000;", "MD0C;")
}

func TestSetDoesNotTakeAReply(t *testing.T) {
	r := newRig(false)
	a, b := r.client("a"), r.client("b")
	r.onCommand(a, "FA007074000;")
	r.onCommand(b, "FA;")
	r.tick(time.Now().Add(gateWait + time.Millisecond))
	r.onReply("FA007074000;", time.Now())
	want(t, "a", read(a))
	want(t, "b", read(b), "FA007074000;")
}

func TestReceiveOnly(t *testing.T) {
	r := newRig(false)
	a := r.client("a")
	for _, c := range []string{"TX1;", "tx2;", "MX1;", "KY01;", "AC002;", "AC003;"} {
		r.onCommand(a, c)
		want(t, c, read(a), "?;")
	}
	want(t, "radio", r.got)
	r.onCommand(a, "TX0;")
	want(t, "unkey passes", r.got, "TX0;")
}

func TestUnkeyOvertakesAQueuedKey(t *testing.T) {
	r := newRig(true)
	a, b := r.client("a"), r.client("b")
	r.onCommand(a, "FA;")
	r.onCommand(b, "TX1;") // waits for a's reply
	r.onCommand(b, "TX0;")
	r.onReply("FA014074000;", time.Now())
	r.tick(time.Now().Add(time.Second))
	want(t, "radio", r.got, "FA;", "TX0;")
}

func TestOnlyOneKeys(t *testing.T) {
	r := newRig(true)
	a, b := r.client("a"), r.client("b")
	r.onCommand(a, "TX1;")
	r.onCommand(b, "TX1;")
	r.tick(time.Now().Add(gateWait + time.Millisecond))
	want(t, "b", read(b), "?;")
	want(t, "radio", r.got, "TX1;")
}

func TestUnkeyWhenTheProgramDies(t *testing.T) {
	r := newRig(true)
	a := r.client("a")
	r.onCommand(a, "TX1;")
	r.remove(a)
	want(t, "radio", r.got, "TX1;", "TX0;")
}

func TestMaxTX(t *testing.T) {
	r := newRig(true)
	r.onCommand(r.client("a"), "TX1;")
	r.confirmAt = time.Time{}
	r.tick(time.Now().Add(89 * time.Second))
	want(t, "before", r.got, "TX1;")
	r.tick(time.Now().Add(91 * time.Second))
	want(t, "after", r.got, "TX1;", "TX0;")
}

func TestRefusedByServer(t *testing.T) {
	r := newRig(true)
	a := r.client("a")
	r.onCommand(a, "TX1;")
	now := time.Now().Add(confirmWait + time.Millisecond)
	r.tick(now)
	r.onReply("TX0;", now)
	want(t, "radio", r.got, "TX1;", "TX;", "TX0;")
	want(t, "a does not see the broker's query", read(a))
	if r.keyed != nil {
		t.Error("still keyed")
	}
}

func TestAutoInformationPerProgram(t *testing.T) {
	r := newRig(false)
	a, b := r.client("a"), r.client("b")
	r.onCommand(a, "AI1;")
	r.onCommand(b, "AI0;")
	want(t, "b cannot switch it off for a", r.got, "AI1;", "AI1;")
	r.onReply("FA014074000;", time.Now())
	want(t, "a", read(a), "FA014074000;")
	want(t, "b", read(b))
	r.remove(a)
	want(t, "off with the last one", r.got, "AI1;", "AI1;", "AI0;")
}
