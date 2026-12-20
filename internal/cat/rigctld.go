// SPDX-License-Identifier: GPL-3.0-or-later

package cat

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// A port that speaks the rigctld network protocol, for programs such as
// WaveLogGate that want Hamlib's daemon rather than raw CAT. It reads and sets
// frequency, mode and split, and never keys the radio.

// Hamlib's error codes, as rigctld reports them.
const (
	rigEINVAL   = -1
	rigENIMPL   = -4
	rigETIMEOUT = -5
	rigEPROTO   = -8
	rigERJCTED  = -9
	rigENAVAIL  = -11
)

const queryWait = 1500 * time.Millisecond

// FT-710 mode codes (MD0x) and Hamlib's names for them.
var mdName = map[byte]string{
	'1': "LSB", '2': "USB", '3': "CW", '4': "FM", '5': "AM", '6': "RTTY", '7': "CWR",
	'8': "PKTLSB", '9': "RTTYR", 'A': "PKTFM", 'B': "FM", 'C': "PKTUSB", 'D': "AM", 'E': "PSK", 'F': "PKTFM",
}

var nameMD = map[string]byte{
	"LSB": '1', "USB": '2', "CW": '3', "FM": '4', "AM": '5', "RTTY": '6', "CWR": '7',
	"PKTLSB": '8', "RTTYR": '9', "PKTFM": 'A', "PKTUSB": 'C', "PSK": 'E',
	// what a logging program may send on a QSY
	"CW-U": '3', "CW-L": '7', "CWL": '7', "RTTY-R": '9', "RTTY-L": '6', "RTTY-U": '9',
	"DATA-U": 'C', "DATA-L": '8', "DATA": 'C', "DIGI": 'C', "DIGITAL": 'C', "PKT": 'C',
	"FT8": 'C', "FT4": 'C', "JT65": 'C', "JT9": 'C', "JS8": 'C', "WSPR": 'C', "Q65": 'C',
	"MSK144": 'C', "FST4": 'C', "FST4W": 'C', "MFSK": 'C', "OLIVIA": 'C', "CONTESTI": 'C',
	"PSK31": 'E', "PSK63": 'E', "BPSK31": 'E',
}

// The modes "M ?" offers, as a Hamlib bit mask and as names.
const (
	modeMask  = "0x1dbf" // AM CW USB LSB RTTY FM CWR RTTYR PKTLSB PKTUSB PKTFM
	modeNames = "AM CW USB LSB RTTY FM CWR RTTYR PKTLSB PKTUSB PKTFM"
)

// dumpState is what Hamlib's network backend (rigctl -m 2) reads first.
const dumpState = "1\n2\n0\n" +
	"30000.000000 75000000.000000 " + modeMask + " -1 -1 0x3 0x1\n0 0 0 0 0 0 0\n" +
	"1800000.000000 54000000.000000 " + modeMask + " 5000 100000 0x3 0x1\n0 0 0 0 0 0 0\n" +
	modeMask + " 10\n0 0\n" +
	modeMask + " 3000\n0 0\n" +
	"9999\n9999\n0\n0\n10 20 \n6 12 18 \n" +
	"0x0\n0x0\n0x1000\n0x0\n0x0\n0x0\n" +
	// the newer part; ptt_type 0 tells programs that there is no PTT here
	"vfo_ops=0x0\nptt_type=0x0\ntargetable_vfo=0x0\nhas_set_vfo=1\nhas_get_vfo=1\nhas_set_freq=1\nhas_get_freq=1\n" +
	"has_set_conf=0\nhas_get_conf=0\nhas_power2mW=1\nhas_mW2power=0\ntimeout=0\nrig_model=1049\ndone\n"

// ServeRigctld accepts programs on l until ctx ends.
func ServeRigctld(ctx context.Context, l net.Listener, b *Broker, verbose bool) error {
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
		go func() {
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			defer conn.Close()
			// WaveLogGate opens a connection for every command, so these are
			// logged only with -v.
			if verbose {
				log.Printf("rigctld: %s connected", conn.RemoteAddr())
			}
			r := &rigConn{b: b, name: "rigctld " + conn.RemoteAddr().String()}
			r.c = b.Add(r.name)
			defer b.Remove(r.c)
			in := bufio.NewReader(conn)
			for {
				conn.SetReadDeadline(time.Now().Add(10 * time.Minute))
				line, err := in.ReadString('\n')
				if len(line) > maxCommand {
					return
				}
				if line = strings.TrimSpace(line); line != "" {
					reply, quit := r.handle(line)
					conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
					if _, werr := conn.Write([]byte(reply)); werr != nil || quit {
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

type rigConn struct {
	b    *Broker
	c    *Client
	name string
}

var errRefused = errors.New("refused")

// query sends a CAT query and waits for its reply.
func (r *rigConn) query(cmd string) (string, error) {
	for drained := false; !drained; { // a late "?;" for an earlier command
		select {
		case <-r.c.out:
		default:
			drained = true
		}
	}
	r.b.Command(r.c, cmd)
	key := strings.TrimSuffix(cmd, ";")
	t := time.NewTimer(queryWait)
	defer t.Stop()
	for {
		select {
		case s, ok := <-r.c.out:
			if !ok {
				return "", errors.New("closed")
			}
			if s == "?;" {
				return "", errRefused
			}
			if body := strings.TrimSuffix(s, ";"); strings.HasPrefix(body, key) && len(body) > len(key) {
				return body[len(key):], nil
			}
		case <-t.C:
			return "", errors.New("no reply")
		}
	}
}

func rprt(code int) string { return fmt.Sprintf("RPRT %d\n", code) }

func errCode(err error) int {
	if err == errRefused {
		return rigERJCTED
	}
	return rigETIMEOUT
}

// long names of the commands this port knows, mapped to the short ones
var longNames = map[string]string{
	"get_freq": "f", "set_freq": "F", "get_mode": "m", "set_mode": "M", "get_vfo": "v", "set_vfo": "V",
	"get_split_vfo": "s", "set_split_vfo": "S", "get_split_freq": "i", "set_split_freq": "I",
	"get_split_mode": "x", "get_ptt": "t", "set_ptt": "T", "get_level": "l", "set_level": "L",
	"get_func": "u", "set_func": "U", "quit": "q",
}

// handle answers one line. quit asks to close the connection.
func (r *rigConn) handle(line string) (reply string, quit bool) {
	f := strings.Fields(line)
	cmd, args := f[0], f[1:]
	if strings.HasPrefix(cmd, "+") || strings.HasPrefix(cmd, ";") || strings.HasPrefix(cmd, "|") {
		return rprt(rigENIMPL), false // the extended reply format
	}
	if long, ok := strings.CutPrefix(cmd, "\\"); ok {
		switch long {
		case "dump_state":
			return dumpState, false
		case "chk_vfo":
			return "0\n", false
		case "get_powerstat":
			return "1\n", false
		case "power2mW":
			if len(args) < 1 {
				return rprt(rigEINVAL), false
			}
			v, err := strconv.ParseFloat(args[0], 64)
			if err != nil || v < 0 || v > 1 {
				return rprt(rigEINVAL), false
			}
			return fmt.Sprintf("%d\n", int(math.Round(v*100000))), false // FT-710: 100 W
		}
		short, ok := longNames[long]
		if !ok {
			return rprt(rigENIMPL), false
		}
		cmd = short
	}
	switch cmd {
	case "q", "Q":
		return "", true
	case "f":
		return r.freq("FA;")
	case "i":
		return r.freq("FB;")
	case "m":
		return r.mode("MD0;")
	case "x":
		return r.mode("MD1;")
	case "v":
		return "VFOA\n", false
	case "s":
		v, err := r.query("FT;")
		if err != nil {
			return rprt(errCode(err)), false
		}
		if v == "1" {
			return "1\nVFOB\n", false
		}
		return "0\nVFOA\n", false
	case "t":
		v, err := r.query("TX;")
		if err != nil {
			return rprt(errCode(err)), false
		}
		return map[bool]string{true: "0\n", false: "1\n"}[v == "0"], false
	case "l":
		if len(args) < 1 || !strings.EqualFold(args[0], "RFPOWER") {
			return rprt(rigENAVAIL), false
		}
		v, err := r.query("PC;")
		if err != nil {
			return rprt(errCode(err)), false
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return rprt(rigEPROTO), false
		}
		return fmt.Sprintf("%.6f\n", float64(n)/100), false
	case "u":
		return "0\n", false
	case "F", "I", "M", "S", "V":
		return r.set(cmd, args), false
	case "T", "L", "U":
		return rprt(rigENAVAIL), false // never keys, changes nothing else
	}
	return rprt(rigENIMPL), false
}

func (r *rigConn) freq(q string) (string, bool) {
	v, err := r.query(q)
	if err != nil {
		return rprt(errCode(err)), false
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return rprt(rigEPROTO), false
	}
	return fmt.Sprintf("%d\n", n), false
}

func (r *rigConn) mode(q string) (string, bool) {
	v, err := r.query(q)
	if err != nil {
		return rprt(errCode(err)), false
	}
	if len(v) != 1 {
		return rprt(rigEPROTO), false
	}
	name, ok := mdName[v[0]]
	if !ok {
		return rprt(rigEPROTO), false
	}
	width := 3000
	switch name {
	case "CW", "CWR", "PSK":
		width = 500
	case "AM", "FM", "PKTFM":
		width = 9000
	}
	return fmt.Sprintf("%s\n%d\n", name, width), false
}

// set changes frequency, mode or split; not while the radio transmits.
func (r *rigConn) set(cmd string, args []string) string {
	if len(args) < 1 {
		return rprt(rigEINVAL)
	}
	if cmd == "M" && args[0] == "?" {
		return modeNames + "\n" + rprt(0)
	}
	if cmd == "V" {
		if v := strings.ToUpper(args[0]); v == "VFOA" || v == "MAIN" || v == "CURRVFO" {
			return rprt(0)
		}
		return rprt(rigENAVAIL)
	}
	info := r.b.Info()
	if !info.Connected {
		return rprt(rigETIMEOUT)
	}
	if info.Keyed != "" {
		log.Printf("%s: %s %s refused: the radio is transmitting", r.name, cmd, strings.Join(args, " "))
		return rprt(rigERJCTED)
	}
	var cat string
	switch cmd {
	case "F", "I":
		hz, err := strconv.ParseFloat(args[0], 64)
		if err != nil || hz < 30e3 || hz > 75e6 {
			return rprt(rigEINVAL)
		}
		cat = fmt.Sprintf("%s%09d;", map[string]string{"F": "FA", "I": "FB"}[cmd], int(math.Round(hz)))
	case "S":
		cat = map[bool]string{true: "FT1;", false: "FT0;"}[args[0] == "1"]
	case "M":
		name := strings.ToUpper(args[0])
		md, ok := nameMD[name]
		if name == "SSB" {
			md, ok = '2', true
			if v, err := r.query("FA;"); err == nil {
				if hz, err := strconv.Atoi(v); err == nil && hz < 10_000_000 {
					md = '1'
				}
			}
		}
		if !ok {
			return rprt(rigEINVAL)
		}
		cat = "MD0" + string(md) + ";"
	}
	log.Printf("%s: %s %s", r.name, cmd, strings.Join(args, " "))
	r.b.Command(r.c, cat)
	return rprt(0)
}
