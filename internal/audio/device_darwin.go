// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package audio

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// CoreAudio through Audio Queues, which convert the sample rate by themselves.

type propAddr struct{ selector, scope, element uint32 }

type streamDesc struct {
	rate                                                              float64
	format, flags, bytesPacket, framesPacket, bytesFrame, ch, bits, _ uint32
}

type queueBuffer struct { // the start of AudioQueueBuffer
	capacity uint32
	data     unsafe.Pointer
	size     uint32
}

var (
	getSize      func(id uint32, a *propAddr, qn uint32, q unsafe.Pointer, n *uint32) int32
	getData      func(id uint32, a *propAddr, qn uint32, q unsafe.Pointer, n *uint32, data unsafe.Pointer) int32
	newOutput    func(f *streamDesc, cb, user, loop, mode uintptr, flags uint32, q *uintptr) int32
	newInput     func(f *streamDesc, cb, user, loop, mode uintptr, flags uint32, q *uintptr) int32
	allocBuffer  func(q uintptr, n uint32, b *unsafe.Pointer) int32
	enqueue      func(q uintptr, b unsafe.Pointer, n uint32, d uintptr) int32
	setProperty  func(q uintptr, id uint32, data unsafe.Pointer, n uint32) int32
	startQueue   func(q, at uintptr) int32
	disposeQueue func(q uintptr, now bool) int32
	cfToC        func(s uintptr, buf *byte, n int, enc uint32) bool
	cfRelease    func(s uintptr)

	load = sync.OnceValue(func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("CoreAudio: %v", r)
			}
		}()
		lib := func(name string) uintptr {
			h, e := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if e != nil {
				panic(e)
			}
			return h
		}
		ca, at, cf := lib("CoreAudio"), lib("AudioToolbox"), lib("CoreFoundation")
		purego.RegisterLibFunc(&getSize, ca, "AudioObjectGetPropertyDataSize")
		purego.RegisterLibFunc(&getData, ca, "AudioObjectGetPropertyData")
		purego.RegisterLibFunc(&newOutput, at, "AudioQueueNewOutput")
		purego.RegisterLibFunc(&newInput, at, "AudioQueueNewInput")
		purego.RegisterLibFunc(&allocBuffer, at, "AudioQueueAllocateBuffer")
		purego.RegisterLibFunc(&enqueue, at, "AudioQueueEnqueueBuffer")
		purego.RegisterLibFunc(&setProperty, at, "AudioQueueSetProperty")
		purego.RegisterLibFunc(&startQueue, at, "AudioQueueStart")
		purego.RegisterLibFunc(&disposeQueue, at, "AudioQueueDispose")
		purego.RegisterLibFunc(&cfToC, cf, "CFStringGetCString")
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		outputCB = purego.NewCallback(func(user, q uintptr, b unsafe.Pointer) uintptr { serve(user, q, b, true); return 0 })
		inputCB = purego.NewCallback(func(user, q uintptr, b unsafe.Pointer, _ uintptr, _ uintptr, _ uintptr) uintptr {
			serve(user, q, b, false)
			return 0
		})
		return nil
	})

	outputCB, inputCB uintptr
	queues            sync.Map // number -> *queue, for the callbacks
	queueNo           atomic.Uintptr
)

type queue struct {
	use  func([]int16)
	last atomic.Int64
}

func cc(s string) uint32 { return uint32(s[0])<<24 | uint32(s[1])<<16 | uint32(s[2])<<8 | uint32(s[3]) }

const (
	systemObject = 1
	bufFrames    = devRate / 50 // 20 ms
	numBufs      = 4
)

// serve handles one buffer on CoreAudio's own thread.
func serve(user, q uintptr, b unsafe.Pointer, output bool) {
	v, ok := queues.Load(user)
	if !ok {
		return
	}
	s := v.(*queue)
	s.last.Store(time.Now().UnixNano())
	hd := (*queueBuffer)(b)
	if output {
		hd.size = 4 * bufFrames
	}
	if n := int(hd.size) / 4; n > 0 {
		s.use(unsafe.Slice((*int16)(hd.data), 2*n))
	}
	enqueue(q, b, 0, 0)
}

// text reads a CFString property; the caller gets the reference as well and
// must release it.
func text(id uint32, selector string) (string, uintptr) {
	a, n := propAddr{cc(selector), cc("glob"), 0}, uint32(8)
	var s uintptr
	if getData(id, &a, 0, nil, &n, unsafe.Pointer(&s)) != 0 || s == 0 {
		return "", 0
	}
	buf := make([]byte, 512)
	if !cfToC(s, &buf[0], len(buf), 0x08000100) { // UTF-8
		cfRelease(s)
		return "", 0
	}
	for i, c := range buf {
		if c == 0 {
			return string(buf[:i]), s
		}
	}
	return "", s
}

func ids() ([]uint32, error) {
	if err := load(); err != nil {
		return nil, err
	}
	a, n := propAddr{cc("dev#"), cc("glob"), 0}, uint32(0)
	if r := getSize(systemObject, &a, 0, nil, &n); r != 0 {
		return nil, fmt.Errorf("CoreAudio error %d", r)
	}
	if n < 4 {
		return nil, nil
	}
	list := make([]uint32, n/4)
	if r := getData(systemObject, &a, 0, nil, &n, unsafe.Pointer(&list[0])); r != 0 {
		return nil, fmt.Errorf("CoreAudio error %d", r)
	}
	return list[:n/4], nil
}

// List returns the sound devices.
func List() ([]Device, error) {
	list, err := ids()
	if err != nil {
		return nil, err
	}
	var devs []Device
	for _, id := range list {
		name, ref := text(id, "lnam")
		if ref == 0 {
			continue
		}
		cfRelease(ref)
		for _, output := range []bool{true, false} {
			a, n := propAddr{cc("stm#"), cc("inpt"), 0}, uint32(0)
			if output {
				a.scope = cc("outp")
			}
			if getSize(id, &a, 0, nil, &n) == 0 && n > 0 {
				devs = append(devs, Device{ID: name, Name: name, Output: output})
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
	return pick(devs, []cable{{"BlackHole 2ch", "BlackHole 2ch"}, {"BlackHole 16ch", "BlackHole 16ch"}, {"BlackHole 64ch", "BlackHole 64ch"}},
		o, "brew install blackhole-2ch blackhole-16ch, then restart")
}

func cleanup() {}

func stream(ctx context.Context, name string, output bool, use func([]int16)) error {
	list, err := ids()
	if err != nil {
		return err
	}
	var uid uintptr
	for _, id := range list {
		s, ref := text(id, "lnam")
		if ref != 0 {
			cfRelease(ref)
		}
		if s == name {
			_, uid = text(id, "uid ")
			break
		}
	}
	if uid == 0 {
		return errors.New("the device is gone")
	}
	defer cfRelease(uid)

	s := &queue{use: use}
	s.last.Store(time.Now().UnixNano())
	no := queueNo.Add(1)
	queues.Store(no, s)
	defer queues.Delete(no)
	f := streamDesc{rate: devRate, format: cc("lpcm"), flags: 4 | 8, bytesPacket: 4, framesPacket: 1, bytesFrame: 4, ch: 2, bits: 16}
	var q uintptr
	create, cb := newInput, inputCB
	if output {
		create, cb = newOutput, outputCB
	}
	if r := create(&f, cb, no, 0, 0, 0, &q); r != 0 {
		return fmt.Errorf("opening the audio queue: error %d", r)
	}
	defer disposeQueue(q, true)
	if r := setProperty(q, cc("aqcd"), unsafe.Pointer(&uid), 8); r != 0 {
		return fmt.Errorf("choosing the device: error %d", r)
	}
	for range numBufs {
		var b unsafe.Pointer
		if r := allocBuffer(q, 4*bufFrames, &b); r != 0 {
			return fmt.Errorf("audio buffer: error %d", r)
		}
		if output {
			serve(no, q, b, true)
		} else if r := enqueue(q, b, 0, 0); r != 0 {
			return fmt.Errorf("audio buffer: error %d", r)
		}
	}
	if r := startQueue(q, 0); r != 0 {
		return fmt.Errorf("starting: error %d", r)
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if time.Since(time.Unix(0, s.last.Load())) > 3*time.Second {
				return errors.New("the device stopped")
			}
		}
	}
}

func playDevice(ctx context.Context, device string, pull func([]int16)) error {
	return stream(ctx, device, true, pull)
}

func recordDevice(ctx context.Context, device string, push func([]int16)) error {
	return stream(ctx, device, false, push)
}
