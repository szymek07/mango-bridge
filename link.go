// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"log"
	"sync"
	"time"

	"mango-bridge/internal/audio"
	"mango-bridge/internal/cat"
	"mango-bridge/internal/scu"
)

// The unit serves one client; a login takes it over from the one before. Two
// bridges (or a bridge and POTACAT) that both reconnect at once take it from
// each other every minute. So a bridge that keeps losing its session waits:
// once lost, it tries again soon (a network hiccup); lost again within
// lossWindow, it waits secondWait; a third time, it waits for the operator.
const (
	firstPause  = 2 * time.Second
	longestDial = time.Minute // between failed logins
	lossWindow  = 10 * time.Minute
	secondWait  = 2 * time.Minute
)

// link is the state of the connection, for the status page.
type link struct {
	mu     sync.Mutex
	state  string // connected, connecting, waiting, stopped
	reason string
	until  time.Time // end of the wait (waiting only)
	wake   chan struct{}
}

func newLink() *link { return &link{state: "connecting", wake: make(chan struct{}, 1)} }

func (l *link) set(state, reason string, until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state, l.reason, l.until = state, reason, until
}

// Info is shown on the status page.
func (l *link) Info() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := map[string]any{"state": l.state, "reason": l.reason}
	if !l.until.IsZero() {
		m["seconds_left"] = max(0, int(time.Until(l.until).Seconds()))
	}
	return m
}

// Now ends a wait at once (the page's "connect now").
func (l *link) Now() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// sleep waits for d (0: until woken). It reports false when ctx ended.
func (l *link) sleep(ctx context.Context, d time.Duration) bool {
	select { // a click from before does not count
	case <-l.wake:
	default:
	}
	var timeout <-chan time.Time
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case <-timeout:
	case <-l.wake:
		log.Printf("connecting now, as asked on the status page")
	case <-ctx.Done():
		return false
	}
	return true
}

// connect keeps a session open, and backs off as described above.
func connect(ctx context.Context, cfg scu.Config, b *cat.Broker, e *audio.Engine, l *link) {
	dialPause := firstPause
	var losses []time.Time // sessions lost within lossWindow
	for ctx.Err() == nil {
		l.set("connecting", "", time.Time{})
		s, err := scu.Dial(ctx, cfg)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("not connected: %v; next attempt in %.0f s", err, dialPause.Seconds())
			l.set("waiting", err.Error(), time.Now().Add(dialPause))
			if !l.sleep(ctx, dialPause) {
				return
			}
			dialPause = min(2*dialPause, longestDial)
			continue
		}
		dialPause = firstPause
		log.Printf("connected to %s:%d", cfg.Host, cfg.Port)
		l.set("connected", "", time.Time{})
		start := time.Now()
		b.Connected(s.SendCAT)
		if e != nil {
			e.Connected(s.SendAudio)
			err = s.Run(ctx, b.Reply, e.Receive)
		} else {
			err = s.Run(ctx, b.Reply, nil)
		}
		if ctx.Err() != nil {
			<-b.Done() // it may still have to send TX0;
			s.Close()
			return
		}
		b.Disconnected()
		if e != nil {
			e.Connected(nil)
		}
		s.Close()

		now := time.Now()
		if now.Sub(start) >= lossWindow {
			losses = nil // it ran well for a while
		}
		losses = append(losses, now)
		for len(losses) > 0 && now.Sub(losses[0]) > lossWindow {
			losses = losses[1:]
		}
		// "Port unreachable" (scu.ErrTakenOver) comes from a SCU-LAN10 that
		// another client took over, but also from a restarted mango-remote, so it
		// counts like any other loss.
		n := len(losses)
		switch {
		case n <= 1:
			log.Printf("session lost: %v; next attempt in %.0f s", err, firstPause.Seconds())
			l.set("waiting", err.Error(), now.Add(firstPause))
			if !l.sleep(ctx, firstPause) {
				return
			}
		case n == 2:
			log.Printf("session lost again: %v. Probably another client (a second bridge, POTACAT) uses the unit: "+
				"waiting %.0f min so as not to take it from them; \"connect now\" on the status page tries at once",
				err, secondWait.Minutes())
			l.set("waiting", "sesja utracona drugi raz w ciągu 10 min: inny klient używa Mango?", now.Add(secondWait))
			if !l.sleep(ctx, secondWait) {
				return
			}
		default:
			log.Printf("session lost %d times within %.0f min: %v. Not connecting again by itself: "+
				"close the other client, then press \"connect now\" on the status page or restart the bridge",
				n, lossWindow.Minutes(), err)
			l.set("stopped", "sesja utracona kilka razy: inny klient używa Mango? Zamknij go i kliknij „Połącz teraz”", time.Time{})
			if !l.sleep(ctx, 0) {
				return
			}
			losses = nil
		}
	}
}
