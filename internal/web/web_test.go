// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net"
	"net/http"
	"testing"
)

func TestServe(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unkeyed, reconnected := 0, 0
	go Serve(t.Context(), l, func() map[string]any { return map[string]any{} }, &Log{}, func() { unkeyed++ }, func() { reconnected++ })
	for _, c := range []struct {
		method, path, host, header string
		want                       int
	}{
		{"GET", "/", "", "", 200}, {"GET", "/state", "", "", 200}, {"GET", "/state", "localhost:1", "", 200},
		{"GET", "/state", "evil.example", "", 403}, {"POST", "/unkey", "", "", 403}, {"POST", "/unkey", "", "1", 204},
		{"POST", "/reconnect", "", "", 403}, {"POST", "/reconnect", "", "1", 204},
	} {
		r, _ := http.NewRequest(c.method, "http://"+l.Addr().String()+c.path, nil)
		r.Host = c.host
		if c.header != "" {
			r.Header.Set("X-Mango-Bridge", c.header)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%+v: %d", c, resp.StatusCode)
		}
	}
	if unkeyed != 1 || reconnected != 1 {
		t.Errorf("unkeyed %d times, reconnected %d times", unkeyed, reconnected)
	}
}
