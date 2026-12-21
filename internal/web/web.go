// SPDX-License-Identifier: GPL-3.0-or-later

// Package web is the local status page.
package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var page []byte

// Log keeps the last lines of the log; use it as a log writer.
type Log struct {
	mu    sync.Mutex
	lines []string
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimRight(string(p), "\n"))
	if n := len(l.lines) - 100; n > 0 {
		l.lines = append([]string(nil), l.lines[n:]...)
	}
	return len(p), nil
}

func (l *Log) last() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.lines...)
}

// Serve runs the page on l until ctx ends. state is sent as JSON.
// unkey and reconnect are the page's two buttons.
func Serve(ctx context.Context, l net.Listener, state func() map[string]any, lines *Log, unkey, reconnect func()) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Write(page)
	})
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		s := state()
		s["log"] = lines.last()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s)
	})
	for path, f := range map[string]func(){"/unkey": unkey, "/reconnect": reconnect} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Mango-Bridge") == "" { // other web sites cannot send this
				http.Error(w, "header missing", http.StatusForbidden)
				return
			}
			f()
			w.WriteHeader(http.StatusNoContent)
		})
	}
	srv := &http.Server{Handler: local(l, mux), ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	srv.Serve(l)
}

// local refuses foreign host names on a loopback listener (DNS rebinding).
func local(l net.Listener, next http.Handler) http.Handler {
	a, ok := l.Addr().(*net.TCPAddr)
	loopback := ok && a.IP.IsLoopback()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if loopback && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "use 127.0.0.1", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
