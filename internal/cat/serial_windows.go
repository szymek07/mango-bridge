// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	getCommState    = kernel32.NewProc("GetCommState")
	setCommState    = kernel32.NewProc("SetCommState")
	setCommTimeouts = kernel32.NewProc("SetCommTimeouts")
	getModemStatus  = kernel32.NewProc("GetCommModemStatus")
)

type dcb struct {
	length, baud, flags      uint32
	_, xonLim, xoffLim       uint16
	byteSize, parity, stop   byte
	xon, xoff, err, eof, evt byte
	_                        uint16
}

// ServeSerial uses one end of a virtual port pair such as com0com's, path "COM20".
// The program opens the other end.
func ServeSerial(ctx context.Context, path string, b *Broker) error {
	if !strings.HasPrefix(path, `\\`) {
		path = `\\.\` + path
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	d := dcb{}
	d.length = uint32(unsafe.Sizeof(d))
	if r, _, err := getCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return err
	}
	const binary, dtrOn, rtsOn = 1, 1 << 4, 1 << 12
	d.baud, d.flags, d.byteSize, d.parity, d.stop = 115200, binary|dtrOn|rtsOn, 8, 0, 0
	if r, _, err := setCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return err
	}
	// reading returns what is there, or nothing after 10 ms: the handle serves one
	// call at a time, so a waiting read would hold up the replies
	t := [5]uint32{0xFFFFFFFF, 0xFFFFFFFF, 10, 0, 2000}
	if r, _, err := setCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&t))); r == 0 {
		return err
	}
	log.Printf("CAT for programs on the serial port paired with %s", strings.TrimPrefix(path, `\\.\`))
	for ctx.Err() == nil {
		buf := make([]byte, 1024)
		n, err := syscall.Read(h, buf)
		if err != nil {
			return err
		}
		if n > 0 {
			serve(&comPort{h: h, ctx: ctx, first: buf[:n]}, strings.TrimPrefix(path, `\\.\`), b)
		}
	}
	return nil
}

// comPort is one program's use of the port. The program counts as gone when its
// DTR, seen here as DSR, goes off after it was on.
type comPort struct {
	h      syscall.Handle
	ctx    context.Context
	first  []byte
	dsr    bool
	mu     sync.Mutex
	closed bool
}

func (p *comPort) done() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed || p.ctx.Err() != nil
}

func (p *comPort) Read(b []byte) (int, error) {
	if len(p.first) > 0 {
		n := copy(b, p.first)
		p.first = p.first[n:]
		return n, nil
	}
	for !p.done() {
		n, err := syscall.Read(p.h, b)
		if n > 0 || err != nil {
			return n, err
		}
		const dsrOn = 0x20
		var s uint32
		if r, _, _ := getModemStatus.Call(uintptr(p.h), uintptr(unsafe.Pointer(&s))); r != 0 {
			if on := s&dsrOn != 0; on {
				p.dsr = true
			} else if p.dsr {
				break
			}
		}
		time.Sleep(time.Millisecond)
	}
	return 0, os.ErrClosed
}

func (p *comPort) Write(b []byte) (int, error) {
	if p.done() {
		return 0, os.ErrClosed
	}
	return syscall.Write(p.h, b)
}

func (p *comPort) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}
