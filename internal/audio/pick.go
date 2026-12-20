// SPDX-License-Identifier: GPL-3.0-or-later

package audio

import (
	"errors"
	"fmt"
	"strings"
)

// Device is one direction of a sound device.
type Device struct {
	ID     string
	Name   string
	Output bool // sound can be played to it
}

// cable is a virtual cable: what is played to out can be recorded from in.
// The fields are beginnings of device names.
type cable struct{ out, in string }

func find(devs []Device, name string, output bool) *Device {
	for _, exact := range []bool{true, false} {
		for i, d := range devs {
			if d.Output != output {
				continue
			}
			if exact && strings.EqualFold(d.Name, name) || !exact && strings.HasPrefix(strings.ToLower(d.Name), strings.ToLower(name)) {
				return &devs[i]
			}
		}
	}
	return nil
}

// pick chooses one cable for each direction. It never falls back to a real
// sound card: the radio would come out of the speakers, or worse, the room's
// microphone would go on the air.
func pick(devs []Device, cables []cable, o Options, hint string) (devices, error) {
	var d devices
	used := ""
	cableOf := func(name string, output bool) *cable {
		for i, c := range cables {
			end := c.in
			if output {
				end = c.out
			}
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(end)) {
				return &cables[i]
			}
		}
		return nil
	}
	choose := func(want string, output bool, what string) (id, other string, err error) {
		if want != "" {
			dev := find(devs, want, output)
			if dev == nil {
				return "", "", fmt.Errorf("no device for %s named %q (see --list-devices)", what, want)
			}
			if c := cableOf(dev.Name, output); c != nil {
				if c.out == used {
					return "", "", errors.New("receive and transmit audio need two different virtual cables")
				}
				used, other = c.out, c.in
				if !output {
					other = c.out
				}
				if o := find(devs, other, !output); o != nil {
					other = o.Name
				}
				return dev.ID, other, nil
			}
			return dev.ID, "the other end of " + dev.Name, nil
		}
		for i, c := range cables {
			out, in := find(devs, c.out, true), find(devs, c.in, false)
			if out == nil || in == nil || c.out == used {
				continue
			}
			if output && o.TXDevice != "" && cableOf(o.TXDevice, false) == &cables[i] {
				continue // the user reserved it for the other direction
			}
			used = c.out
			if output {
				return out.ID, in.Name, nil
			}
			return in.ID, out.Name, nil
		}
		return "", "", fmt.Errorf("no free virtual cable for %s: %s", what, hint)
	}
	var err error
	if d.play, d.input, err = choose(o.RXDevice, true, "receive audio"); err != nil {
		return d, err
	}
	d.record, d.output, err = choose(o.TXDevice, false, "transmit audio")
	return d, err
}
