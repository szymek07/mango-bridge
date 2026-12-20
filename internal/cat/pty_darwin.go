// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"strings"
	"syscall"
	"unsafe"
)

const getTermios, setTermios = syscall.TIOCGETA, syscall.TIOCSETA

func ptyName(fd int) (string, error) {
	if err := ioctl(fd, syscall.TIOCPTYGRANT, 0); err != nil {
		return "", err
	}
	if err := ioctl(fd, syscall.TIOCPTYUNLK, 0); err != nil {
		return "", err
	}
	var buf [128]byte
	if err := ioctl(fd, syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&buf[0]))); err != nil {
		return "", err
	}
	name, _, _ := strings.Cut(string(buf[:]), "\x00")
	return name, nil
}

// opened: before the first program opens the port, a read may just block.
// Nothing to answer then, so waiting for its first command is enough.
func opened(int) bool { return false }
