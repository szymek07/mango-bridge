// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"fmt"
	"syscall"
	"unsafe"
)

const getTermios, setTermios = syscall.TCGETS, syscall.TCSETS

func ptyName(fd int) (string, error) {
	var unlock, n int32
	if err := ioctl(fd, syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); err != nil {
		return "", err
	}
	if err := ioctl(fd, syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); err != nil {
		return "", err
	}
	return fmt.Sprintf("/dev/pts/%d", n), nil
}

// opened: a read that would block means that a program has the port open.
func opened(int) bool { return true }
