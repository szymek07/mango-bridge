// SPDX-License-Identifier: GPL-3.0-or-later

// mango-bridge connects local programs such as WSJT-X to a radio behind an
// SCU-LAN10 or mango-remote.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"mango-bridge/internal/audio"
	"mango-bridge/internal/cat"
	"mango-bridge/internal/scu"
	"mango-bridge/internal/web"
)

func credentials(path string) (user, password string, err error) {
	user, password = os.Getenv("SCU_USER"), os.Getenv("SCU_PASS")
	if user != "" && password != "" {
		return user, password, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("%w (user on line 1, password on line 2; or set SCU_USER and SCU_PASS)", err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
			return "", "", fmt.Errorf("%s is readable by others: chmod 600", path)
		}
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(lines) < 2 || lines[0] == "" || lines[1] == "" {
		return "", "", fmt.Errorf("%s needs the user on line 1 and the password on line 2", path)
	}
	return strings.TrimSpace(lines[0]), lines[1], nil
}

// connect keeps a session open. The pause between attempts grows, so that two
// clients do not take the unit from each other every few seconds.
func connect(ctx context.Context, cfg scu.Config, b *cat.Broker, e *audio.Engine) {
	const first, longest = 2 * time.Second, time.Minute
	pause := first
	for ctx.Err() == nil {
		s, err := scu.Dial(ctx, cfg)
		if err == nil {
			log.Printf("connected to %s:%d", cfg.Host, cfg.Port)
			start := time.Now()
			b.Connected(s.SendCAT)
			if e != nil {
				e.Connected(s.SendAudio)
				err = s.Run(ctx, b.Reply, e.Receive)
			} else {
				err = s.Run(ctx, b.Reply, nil)
			}
			if ctx.Err() != nil {
				<-b.Done() // it may still have to send TX0;
				s.Close()
				return
			}
			b.Disconnected()
			if e != nil {
				e.Connected(nil)
			}
			s.Close()
			if time.Since(start) > longest {
				pause = first
			}
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("not connected: %v; next attempt in %.0f s", err, pause.Seconds())
		select {
		case <-time.After(pause):
		case <-ctx.Done():
		}
		pause = min(2*pause, longest)
	}
}

// readConfig sets flags from a file of name=value lines. Flags on the command
// line win, as they are parsed later.
func readConfig(path string, required bool) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && !required {
		return nil
	}
	if err != nil {
		return err
	}
	for i, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		if l == "" || l[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			return fmt.Errorf("%s line %d: name=value expected", path, i+1)
		}
		if err := flag.Set(strings.TrimSpace(k), strings.TrimSpace(v)); err != nil {
			return fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
	}
	return nil
}

func listDevices() error {
	devs, err := audio.List()
	if err != nil {
		return err
	}
	for _, output := range []bool{true, false} {
		fmt.Println(map[bool]string{true: "for --rx-device:", false: "for --tx-device:"}[output])
		for _, d := range devs {
			if d.Output == output {
				fmt.Println("  " + d.Name)
			}
		}
	}
	return nil
}

func run() error {
	home, _ := os.UserHomeDir()
	host := flag.String("host", os.Getenv("SCU_HOST"), "address of the Mango or SCU-LAN10 (or SCU_HOST)")
	port := flag.Int("port", 50000, "its control port")
	creds := flag.String("credentials", filepath.Join(home, ".config", "mango-remote", "credentials"), "file with the user on line 1 and the password on line 2")
	baud := flag.Int("baud", 115200, "CAT-1 RATE of the radio: FT-710 115200, FTDX10/FTDX101 38400 (mango-remote uses its own setting)")
	listen := flag.String("cat-listen", "127.0.0.1:4532", "where programs find raw CAT over TCP")
	rigctld := flag.String("rigctld-listen", "127.0.0.1:4534", "where programs such as WaveLogGate find a rigctld (Hamlib NET rigctl) that never transmits; empty = off")
	allowTX := flag.Bool("allow-tx", false, "let programs key the radio")
	maxTX := flag.Duration("max-tx", 90*time.Second, "longest transmission")
	serial := flag.String("cat-serial", "", "also a serial port for programs: Linux, macOS: link to make, such as ~/.mango-cat; Windows: one end of a com0com pair, such as COM20")
	page := flag.String("web", "127.0.0.1:4580", "status page; empty = off")
	noAudio := flag.Bool("no-audio", false, "CAT only")
	rxDevice := flag.String("rx-device", "", "play the receiver to this device (default: a virtual one)")
	txDevice := flag.String("tx-device", "", "take the sound to transmit from this device (default: a virtual one)")
	rxGain := flag.Float64("rx-gain", 0, "receive level in dB")
	txGain := flag.Float64("tx-gain", 0, "transmit level in dB")
	buffer := flag.Duration("buffer", 200*time.Millisecond, "receive buffer; more for a poor network")
	list := flag.Bool("list-devices", false, "show the sound devices and stop")
	defaultConfig := filepath.Join(home, ".config", "mango-bridge", "config")
	flag.String("config", defaultConfig, "file with options, one name=value per line")
	verbose := flag.Bool("v", false, "log every CAT command and reply")
	path, required := defaultConfig, false
	for i, a := range os.Args[1:] { // needed before the others are parsed
		if !strings.HasPrefix(a, "-") {
			continue
		}
		a = strings.TrimLeft(a, "-")
		if v, ok := strings.CutPrefix(a, "config="); ok {
			path, required = v, true
		} else if a == "config" && i+2 < len(os.Args) {
			path, required = os.Args[i+2], true
		}
	}
	if err := readConfig(path, required); err != nil {
		return err
	}
	flag.Parse()
	if *list {
		return listDevices()
	}
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	if *host == "" {
		return errors.New("--host is missing")
	}
	user, password, err := credentials(*creds)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if a, ok := l.Addr().(*net.TCPAddr); ok && !a.IP.IsLoopback() {
		log.Printf("WARNING: %s is open to the network and has no password", l.Addr())
	}
	lines := &web.Log{}
	log.SetOutput(io.MultiWriter(os.Stderr, lines))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	log.Printf("CAT for programs on %s, %s", l.Addr(), map[bool]string{true: "TRANSMITTING ALLOWED", false: "receive only"}[*allowTX])

	var engine *audio.Engine
	audioError := ""
	if !*noAudio {
		engine, err = audio.New(audio.Options{RXDevice: *rxDevice, TXDevice: *txDevice, RXGain: *rxGain, TXGain: *txGain, Buffer: *buffer})
		if err != nil {
			audioError = err.Error()
			log.Printf("NO AUDIO, CAT only: %v", err)
		} else {
			defer engine.Close()
			st := engine.Status()
			log.Printf("audio: in the program choose input %q and output %q", st.Input, st.Output)
		}
	}
	opt := cat.Options{AllowTX: *allowTX, MaxTX: *maxTX, Verbose: *verbose}
	var wg sync.WaitGroup
	if engine != nil {
		opt.OnKey = engine.SetKeyed
		wg.Go(func() { engine.Run(ctx) })
	}
	b := cat.NewBroker(opt)
	go b.Run(ctx)
	wg.Go(func() {
		connect(ctx, scu.Config{Host: *host, Port: *port, User: user, Password: password, Baud: *baud, Audio: engine != nil}, b, engine)
	})
	if *serial != "" {
		path := *serial
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			path = filepath.Join(home, rest)
		}
		wg.Go(func() {
			if err := cat.ServeSerial(ctx, path, b); err != nil {
				log.Printf("serial port %s: %v", path, err)
			}
		})
	}
	if *rigctld != "" {
		if rl, err := net.Listen("tcp", *rigctld); err != nil {
			log.Printf("no rigctld port: %v", err)
		} else {
			if a, ok := rl.Addr().(*net.TCPAddr); ok && !a.IP.IsLoopback() {
				log.Printf("WARNING: %s is open to the network and has no password", rl.Addr())
			}
			log.Printf("rigctld (Hamlib NET rigctl, no transmitting) on %s", rl.Addr())
			wg.Go(func() {
				if err := cat.ServeRigctld(ctx, rl, b, *verbose); err != nil {
					log.Printf("rigctld port: %v", err)
				}
			})
		}
	}
	if *page != "" {
		if wl, err := net.Listen("tcp", *page); err != nil {
			log.Printf("no status page: %v", err)
		} else {
			log.Printf("status page: http://%s/", wl.Addr())
			wg.Go(func() {
				web.Serve(ctx, wl, func() map[string]any {
					s := map[string]any{"host": *host, "cat": b.Info(), "audio_error": audioError}
					if engine != nil {
						s["audio"] = engine.Status()
					}
					return s
				}, lines, func() { b.Unkey("status page") })
			})
		}
	}
	err = cat.Serve(ctx, l, b)
	cancel()
	wg.Wait()
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "mango-bridge:", err)
		os.Exit(1)
	}
}
