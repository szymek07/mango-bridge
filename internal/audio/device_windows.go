// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package audio

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// WinMM: old, simple, and Windows converts the sample rate by itself.
var (
	winmm    = syscall.NewLazyDLL("winmm.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	createEvent = kernel32.NewProc("CreateEventW")

	outNumDevs   = winmm.NewProc("waveOutGetNumDevs")
	outDevCaps   = winmm.NewProc("waveOutGetDevCapsW")
	outOpen      = winmm.NewProc("waveOutOpen")
	outPrepare   = winmm.NewProc("waveOutPrepareHeader")
	outUnprepare = winmm.NewProc("waveOutUnprepareHeader")
	outWrite     = winmm.NewProc("waveOutWrite")
	outReset     = winmm.NewProc("waveOutReset")
	outClose     = winmm.NewProc("waveOutClose")
	inNumDevs    = winmm.NewProc("waveInGetNumDevs")
	inDevCaps    = winmm.NewProc("waveInGetDevCapsW")
	inOpen       = winmm.NewProc("waveInOpen")
	inPrepare    = winmm.NewProc("waveInPrepareHeader")
	inUnprepare  = winmm.NewProc("waveInUnprepareHeader")
	inAddBuffer  = winmm.NewProc("waveInAddBuffer")
	inStart      = winmm.NewProc("waveInStart")
	inReset      = winmm.NewProc("waveInReset")
	inClose      = winmm.NewProc("waveInClose")
	vbCables     = []cable{{"CABLE Input", "CABLE Output"}, {"CABLE-A Input", "CABLE-A Output"}, {"CABLE-B Input", "CABLE-B Output"}, {"Hi-Fi Cable Input", "Hi-Fi Cable Output"}}
)

const (
	callbackEvent = 0x50000
	whdrDone      = 1
	bufFrames     = devRate / 50 // 20 ms
	numBufs       = 5
)

type waveFormat struct {
	tag, channels  uint16
	rate, bytesSec uint32
	align, bits    uint16
	extra          uint16
}

type waveHdr struct {
	data         unsafe.Pointer
	length       uint32
	recorded     uint32
	user         uintptr
	flags, loops uint32
	next         uintptr
	reserved     uintptr
}

type waveCaps struct { // WAVEOUTCAPSW; WAVEINCAPSW is the same without the last field
	mid, pid uint16
	version  uint32
	name     [32]uint16
	formats  uint32
	channels uint16
	_        uint16
	support  uint32
}

func mm(what string, p *syscall.LazyProc, args ...uintptr) error {
	if r, _, _ := p.Call(args...); r != 0 {
		return fmt.Errorf("%s: WinMM error %d", what, r)
	}
	return nil
}

// List returns the sound devices. Windows cuts their names after 31 characters.
func List() ([]Device, error) {
	var devs []Device
	for _, output := range []bool{true, false} {
		num, caps, size := inNumDevs, inDevCaps, unsafe.Sizeof(waveCaps{})-4
		if output {
			num, caps, size = outNumDevs, outDevCaps, unsafe.Sizeof(waveCaps{})
		}
		n, _, _ := num.Call()
		for i := range n {
			var c waveCaps
			if mm("", caps, i, uintptr(unsafe.Pointer(&c)), size) == nil {
				devs = append(devs, Device{ID: strconv.Itoa(int(i)), Name: syscall.UTF16ToString(c.name[:]), Output: output})
			}
		}
	}
	return devs, nil
}

func setup(o Options) (devices, error) {
	devs, err := List()
	if err != nil {
		return devices{}, err
	}
	d, err := pick(devs, vbCables, o, "install VB-CABLE and, as the second one, VB-CABLE A+B or Hi-Fi CABLE (vb-audio.com/Cable), then restart")
	if err != nil {
		return d, err
	}
	// numbers change when devices come and go: keep names, look them up on opening
	for _, v := range devs {
		if v.Output && v.ID == d.play {
			d.play = v.Name
			break
		}
	}
	for _, v := range devs {
		if !v.Output && v.ID == d.record {
			d.record = v.Name
			break
		}
	}
	return d, nil
}

func cleanup() {}

// stream runs buffers of one device through use until ctx ends.
func stream(ctx context.Context, name string, output bool, use func([]int16)) error {
	devs, _ := List()
	dev := find(devs, name, output)
	if dev == nil {
		return errors.New("the device is gone")
	}
	id, _ := strconv.Atoi(dev.ID)
	open, prepare, unprepare, queue, reset, closeDev := inOpen, inPrepare, inUnprepare, inAddBuffer, inReset, inClose
	if output {
		open, prepare, unprepare, queue, reset, closeDev = outOpen, outPrepare, outUnprepare, outWrite, outReset, outClose
	}
	ev, _, err := createEvent.Call(0, 0, 0, 0)
	if ev == 0 {
		return err
	}
	defer syscall.CloseHandle(syscall.Handle(ev))
	f := waveFormat{tag: 1, channels: 2, rate: devRate, bytesSec: devRate * 4, align: 4, bits: 16}
	var h uintptr
	if err := mm("open", open, uintptr(unsafe.Pointer(&h)), uintptr(id), uintptr(unsafe.Pointer(&f)), ev, 0, callbackEvent); err != nil {
		return err
	}
	size := unsafe.Sizeof(waveHdr{})
	// Windows writes to these from outside, so they must stay reachable and in place
	bufs := make([][]int16, numBufs)
	hdrs := make([]*waveHdr, numBufs)
	var pin runtime.Pinner
	defer pin.Unpin()
	defer func() {
		reset.Call(h)
		for _, hd := range hdrs {
			if hd != nil {
				unprepare.Call(h, uintptr(unsafe.Pointer(hd)), size)
			}
		}
		closeDev.Call(h)
	}()
	for i := range hdrs {
		bufs[i] = make([]int16, 2*bufFrames)
		pin.Pin(&bufs[i][0])
		hd := &waveHdr{data: unsafe.Pointer(&bufs[i][0]), length: 4 * bufFrames}
		pin.Pin(hd)
		if err := mm("prepare", prepare, h, uintptr(unsafe.Pointer(hd)), size); err != nil {
			return err
		}
		hdrs[i] = hd
		if err := mm("queue", queue, h, uintptr(unsafe.Pointer(hd)), size); err != nil {
			return err
		}
	}
	if !output {
		if err := mm("start", inStart, h); err != nil {
			return err
		}
	}
	last := time.Now()
	for next := 0; ctx.Err() == nil; {
		hd := hdrs[next]
		if hd.flags&whdrDone == 0 {
			if time.Since(last) > 2*time.Second {
				return errors.New("the device stopped")
			}
			syscall.WaitForSingleObject(syscall.Handle(ev), 100)
			continue
		}
		last = time.Now()
		if output {
			use(bufs[next])
		} else if n := hd.recorded / 4; n > 0 {
			use(bufs[next][:2*n])
		}
		if err := mm("queue", queue, h, uintptr(unsafe.Pointer(hd)), size); err != nil {
			return err
		}
		next = (next + 1) % numBufs
	}
	return nil
}

func playDevice(ctx context.Context, device string, pull func([]int16)) error {
	return stream(ctx, device, true, pull)
}

func recordDevice(ctx context.Context, device string, push func([]int16)) error {
	return stream(ctx, device, false, push)
}
