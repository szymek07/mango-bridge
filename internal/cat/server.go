// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"context"
	"io"
	"log"
	"net"
	"strings"
	"time"
)

const maxCommand = 1024

// Serve accepts programs on l: raw CAT text over TCP. It returns when ctx ends.
func Serve(ctx context.Context, l net.Listener, b *Broker) error {
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go serveConn(ctx, conn, b)
	}
}

func serveConn(ctx context.Context, conn net.Conn, b *Broker) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	serve(conn, conn.RemoteAddr().String(), b)
}

// serve handles one program until it goes away. It closes rw.
func serve(rw io.ReadWriteCloser, name string, b *Broker) {
	log.Printf("program connected: %s", name)
	c := b.Add(name)
	go func() {
		for r := range c.out {
			if d, ok := rw.(interface{ SetWriteDeadline(time.Time) error }); ok {
				d.SetWriteDeadline(time.Now().Add(2 * time.Second))
			}
			if _, err := rw.Write([]byte(r)); err != nil {
				rw.Close() // the read loop below ends and removes the client
			}
		}
		rw.Close()
	}()
	buf := make([]byte, 1024)
	var cmd []byte
	for {
		n, err := rw.Read(buf)
		for _, ch := range buf[:n] {
			if ch < 0x20 || ch > 0x7E { // line ends from a terminal, for example
				continue
			}
			cmd = append(cmd, ch)
			if ch == ';' {
				if s := strings.TrimSpace(string(cmd)); len(s) > 1 {
					b.Command(c, s)
				}
				cmd = cmd[:0]
			}
		}
		if len(cmd) > maxCommand {
			log.Printf("%s does not send CAT commands: disconnected", name)
			break
		}
		if err != nil {
			break
		}
	}
	b.Remove(c)
	rw.Close()
	log.Printf("program disconnected: %s", name)
}
