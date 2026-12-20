// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package cat

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ServeSerial makes a virtual serial port: a pseudo terminal with a symbolic link
// at path. A program that closes the port counts as gone, so PTT is released.
func ServeSerial(ctx context.Context, path string, b *Broker) error {
	if st, err := os.Lstat(path); err == nil && st.Mode()&fs.ModeSymlink == 0 {
		return fmt.Errorf("%s exists and is not a link", path)
	}
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	name, err := ptyName(fd)
	if err != nil {
		return err
	}
	if err := makeRaw(name); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	os.Remove(path)
	if err := os.Symlink(name, path); err != nil {
		return err
	}
	defer os.Remove(path)
	log.Printf("CAT for programs on the serial port %s", path)
	if err := syscall.SetNonblock(fd, true); err != nil {
		return err
	}
	for ctx.Err() == nil {
		// nobody has the port open: reading fails (Linux) or gives nothing (macOS)
		p := &pty{fd: fd, ctx: ctx}
		buf := make([]byte, 1024)
		n, err := syscall.Read(fd, buf)
		if n > 0 {
			p.first = buf[:n]
		} else if !errors.Is(err, syscall.EAGAIN) {
			sleep(ctx, 100*time.Millisecond)
			continue
		} else if !opened(fd) {
			sleep(ctx, 100*time.Millisecond)
			continue
		}
		serve(p, path, b)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// pty is one program's use of the port, from opening to closing.
type pty struct {
	fd     int
	ctx    context.Context
	first  []byte
	mu     sync.Mutex
	closed bool
}

func (p *pty) done() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed || p.ctx.Err() != nil
}

func (p *pty) Read(b []byte) (int, error) {
	if len(p.first) > 0 {
		n := copy(b, p.first)
		p.first = p.first[n:]
		return n, nil
	}
	for !p.done() {
		n, err := syscall.Read(p.fd, b)
		if n > 0 {
			return n, nil
		}
		if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	return 0, os.ErrClosed
}

func (p *pty) Write(b []byte) (int, error) {
	sent := 0
	for end := time.Now().Add(2 * time.Second); sent < len(b); {
		if p.done() || time.Now().After(end) {
			return sent, os.ErrClosed
		}
		n, err := syscall.Write(p.fd, b[sent:])
		if n > 0 {
			sent += n
		} else if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return sent, err
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	}
	return sent, nil
}

// Close ends this use; the port stays.
func (p *pty) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

func ioctl(fd int, req, arg uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, arg); e != 0 {
		return e
	}
	return nil
}

// makeRaw switches echo and line editing off.
func makeRaw(name string) error {
	fd, err := syscall.Open(name, syscall.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var t syscall.Termios
	if err := ioctl(fd, getTermios, uintptr(unsafe.Pointer(&t))); err != nil {
		return err
	}
	t.Iflag = 0
	t.Oflag = 0
	t.Lflag = 0
	t.Cflag = t.Cflag&^(syscall.CSIZE|syscall.PARENB) | syscall.CS8 | syscall.CREAD | syscall.CLOCAL
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
	return ioctl(fd, setTermios, uintptr(unsafe.Pointer(&t)))
}
