// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// PulseAudio or PipeWire, through pactl and pacat.
const (
	rxSink  = "mango_rx"
	rxMic   = "mango_rx_mic"
	txSink  = "mango_tx"
	rxLabel = "Mango-RX"
	txLabel = "Mango-TX"
)

var modules []string // loaded by setup

func pactl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "pactl", args...).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("pactl is missing: install pulseaudio-utils (it works with PipeWire too)")
	}
	if err != nil {
		return "", fmt.Errorf("pactl %s: %w: %s", args[0], err, s)
	}
	return s, nil
}

func setup(o Options) (devices, error) {
	if _, err := exec.LookPath("pacat"); err != nil {
		return devices{}, errors.New("pacat is missing: install pulseaudio-utils (it works with PipeWire too)")
	}
	list, err := pactl("list", "short", "modules")
	if err != nil {
		return devices{}, err
	}
	for _, l := range strings.Split(list, "\n") { // left over from a crash
		f := strings.Fields(l)
		for _, name := range []string{"source_name=" + rxMic, "sink_name=" + rxSink, "sink_name=" + txSink} {
			if len(f) > 2 && strings.Contains(l+" ", name+" ") {
				pactl("unload-module", f[0])
			}
		}
	}
	load := func(args ...string) error {
		id, err := pactl(append([]string{"load-module"}, args...)...)
		if err == nil {
			modules = append(modules, id)
		}
		return err
	}
	d := devices{play: o.RXDevice, record: o.TXDevice, input: "the monitor of " + o.RXDevice, output: "the sink of " + o.TXDevice}
	if o.RXDevice == "" {
		d.play, d.input = rxSink, rxLabel
		err = load("module-null-sink", "sink_name="+rxSink, "rate=48000", "sink_properties=device.description="+rxLabel+"-internal")
		if err == nil { // a real source: some programs hide monitors
			err = load("module-remap-source", "source_name="+rxMic, "master="+rxSink+".monitor", "source_properties=device.description="+rxLabel)
		}
	}
	if err == nil && o.TXDevice == "" {
		d.record, d.output = txSink+".monitor", txLabel
		err = load("module-null-sink", "sink_name="+txSink, "rate=48000", "sink_properties=device.description="+txLabel)
	}
	if err != nil {
		cleanup()
	}
	return d, err
}

func cleanup() {
	for i := len(modules) - 1; i >= 0; i-- {
		pactl("unload-module", modules[i])
	}
	modules = nil
}

// List returns the devices that --rx-device and --tx-device accept.
func List() ([]Device, error) {
	var devs []Device
	for _, kind := range []string{"sinks", "sources"} {
		s, err := pactl("list", "short", kind)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(s, "\n") {
			if f := strings.Fields(l); len(f) > 1 {
				devs = append(devs, Device{ID: f[1], Name: f[1], Output: kind == "sinks"})
			}
		}
	}
	return devs, nil
}

func pacat(ctx context.Context, mode, device, latency string) *exec.Cmd {
	c := exec.CommandContext(ctx, "pacat", mode, "--device="+device, "--raw", "--format=s16le", "--rate=48000",
		"--channels=2", "--latency-msec="+latency, "--client-name=mango-bridge")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl+C is for the bridge only
	c.WaitDelay = time.Second
	return c
}

func failed(c *exec.Cmd, err error, msg *strings.Builder) error {
	if werr := c.Wait(); werr != nil {
		err = werr
	}
	if s := strings.TrimSpace(msg.String()); s != "" {
		return fmt.Errorf("%v: %s", err, s)
	}
	return err
}

func playDevice(ctx context.Context, device string, pull func([]int16)) error {
	c := pacat(ctx, "--playback", device, "60")
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	const setPipeSize = 1031 // F_SETPIPE_SZ; the default of 64 kB would add 340 ms
	syscall.Syscall(syscall.SYS_FCNTL, w.Fd(), setPipeSize, 4096)
	var msg strings.Builder
	c.Stdin, c.Stderr = r, &msg
	err = c.Start()
	r.Close()
	defer w.Close()
	if err != nil {
		return err
	}
	buf, raw := make([]int16, 2*480), make([]byte, 4*480)
	for {
		pull(buf)
		for i, v := range buf {
			binary.LittleEndian.PutUint16(raw[2*i:], uint16(v))
		}
		if _, err := w.Write(raw); err != nil {
			return failed(c, err, &msg)
		}
	}
}

func recordDevice(ctx context.Context, device string, push func([]int16)) error {
	c := pacat(ctx, "--record", device, "20")
	var msg strings.Builder
	c.Stderr = &msg
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	raw, buf := make([]byte, 4*480), make([]int16, 2*480)
	for {
		if _, err := io.ReadFull(out, raw); err != nil {
			return failed(c, err, &msg)
		}
		for i := range buf {
			buf[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
		}
		push(buf)
	}
}
