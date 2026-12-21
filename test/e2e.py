#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""End to end without a radio: simulated FT-710 + mango-remote + mango-bridge + Hamlib.

Needs socat and Hamlib's rigctl. Usage:
  e2e.py --server PATH/mango-remote --bridge PATH/mango-bridge [--socat S] [--rigctl R]
"""
import argparse, os, re, socket, subprocess, sys, tempfile, time, urllib.request

ap = argparse.ArgumentParser()
ap.add_argument('--server', required=True)
ap.add_argument('--bridge', required=True)
ap.add_argument('--socat', default='socat')
ap.add_argument('--rigctl', default='rigctl')
a = ap.parse_args()
here = os.path.dirname(os.path.abspath(__file__))
sim = os.path.join(here, 'sim.py')
d = tempfile.mkdtemp(prefix='mango-bridge-')
BASE, CAT, RIG, WEB = 52000, 45320, 45340, 45800
procs, failed = {}, []


def start(name, *cmd):
    log = open(f'{d}/{name}.log', 'a')
    procs[name] = subprocess.Popen(cmd, stdout=log, stderr=log)


def stop(name, sig=15):
    p = procs.pop(name)
    p.send_signal(sig)
    p.wait(5)


def text(name):
    return open(f'{d}/{name}.log').read()


def radio():
    """Commands the radio got so far."""
    return [l.split(None, 1)[1] for l in open(f'{d}/radio.txt').read().splitlines()]


def wait(what, cond, timeout=8):
    end = time.time() + timeout
    while time.time() < end:
        if cond():
            break
        time.sleep(0.05)
    ok = cond()
    print('ok  ' if ok else 'FAIL', what, flush=True)
    if not ok:
        failed.append(what)


class Prog:
    def __init__(self):
        self.s = socket.create_connection(('127.0.0.1', CAT)); self.s.settimeout(1)

    def ask(self, cmd):
        self.s.sendall(cmd.encode()); r = b''
        try:
            while not r.endswith(b';'):
                r += self.s.recv(256)
        except TimeoutError:
            pass
        return r.decode()


def rigctl(*cmd, port=f'127.0.0.1:{CAT}'):
    p = subprocess.run([a.rigctl, '-m', '1049', '-r', port, *cmd], capture_output=True, text=True, timeout=60)
    return (p.stdout + p.stderr).strip()      # the exit code is 0 even after an error


def server(*extra):
    start('server', a.server, '--bind', '127.0.0.1', '--base-port', str(BASE), '--credentials', f'{d}/cred',
          '--cat', os.path.realpath(f'{d}/host'), '--ptt-port', '', '--baud', '115200', '--rec-cmd', 'sleep 100',
          '--play-cmd', 'cat >/dev/null', '--mixer-cmd', '', '--alsa-card', '', '--no-scope', '--listen-port', '0',
          '--status-file', '', '--ctl', '', *extra)


def bridge(*extra):
    start('bridge', a.bridge, '--host', '127.0.0.1', '--port', str(BASE), '--credentials', f'{d}/cred',
          '--cat-listen', f'127.0.0.1:{CAT}', '--rigctld-listen', f'127.0.0.1:{RIG}', '--web', f'127.0.0.1:{WEB}',
          '--no-audio', *extra)


def rig(cmd):
    """One command on the rigctld port, on a connection of its own as WaveLogGate does."""
    s = socket.create_connection(('127.0.0.1', RIG)); s.settimeout(3)
    s.sendall(cmd.encode() + b'\n'); s.shutdown(socket.SHUT_WR); r = b''
    try:
        while (x := s.recv(4096)):
            r += x
    except TimeoutError:
        pass
    s.close()
    return r.decode()


def connected(n):
    return lambda: text('bridge').count('connected to 127.0.0.1') == n


try:
    fd = os.open(f'{d}/cred', os.O_WRONLY | os.O_CREAT, 0o600)
    os.write(fd, b'tester\nsecret-123\n'); os.close(fd)
    start('socat', a.socat, f'pty,raw,echo=0,link={d}/radio', f'pty,raw,echo=0,link={d}/host')
    time.sleep(1)
    start('sim', sys.executable, sim, f'{d}/radio', 'AC001;', f'{d}/radio.txt')
    time.sleep(0.5)
    server('--allow-tx')
    time.sleep(0.5)

    bridge()                                         # receive only
    wait('login', connected(1))
    p, q = Prog(), Prog()
    wait('two programs read', lambda: p.ask('FA;') == 'FA007107000;' and q.ask('MD0;') == 'MD01;')
    out = rigctl('F', '14074000', 'f')
    wait(f'Hamlib sets and reads the frequency ({out[-60:]!r})', lambda: out == '14074000' and 'FA014074000;' in radio())
    out = rigctl('M', 'PKTUSB', '-1', 'm')
    wait(f'Hamlib sets DATA-U ({out[-60:]!r})', lambda: out.split()[:1] == ['PKTUSB'] and 'MD0C;' in radio())
    out = rigctl('T', '1')
    wait(f'receive only: Hamlib gets an error ({out[-60:]!r})', lambda: 'returning' in out and 'rror' in out)
    wait('receive only: the radio never got TX1;', lambda: 'TX1;' not in radio())
    stop('bridge')

    open(f'{d}/bridge.log', 'w').close()
    link = f'{d}/cat-port'
    bridge('--allow-tx', '--cat-serial', link)
    wait('login with --allow-tx', connected(1))
    out = rigctl('F', '7074000', 'f', port=link)
    wait(f'Hamlib over the virtual serial port ({out[-60:]!r})', lambda: out == '7074000')
    n = len(radio())
    fd = os.open(link, os.O_RDWR | os.O_NOCTTY); os.write(fd, b'TX1;')
    wait('PTT over the serial port', lambda: 'TX1;' in radio()[n:])
    os.close(fd)
    wait('serial port closed while keyed: TX0;', lambda: 'TX0;' in radio()[n:][radio()[n:].index('TX1;'):], 1.5)
    out = rigctl('f', port=link)
    wait(f'the serial port can be opened again ({out[-60:]!r})', lambda: out == '7074000')
    out = rigctl('T', '1', 't', 'T', '0', 't')
    wait(f'Hamlib keys and unkeys ({out[-60:]!r})', lambda: out.split() == ['1', '0'])
    # the rigctld port, as WaveLogGate polls it, and Hamlib's network backend
    got = [rig(c) for c in ('F 14074000', 'M FT8 -1', 'f', 'm', 'u SATMODE', 's', 'l RFPOWER', '\\power2mW 0.1 14074000 PKTUSB')]
    wait(f'rigctld port: QSY and a WaveLogGate poll ({got!r})', lambda: got == ['RPRT 0\n', 'RPRT 0\n', '14074000\n',
         'PKTUSB\n3000\n', '0\n', '0\nVFOA\n', '0.100000\n', '10000\n'] and 'MD0C;' in radio())
    p2 = subprocess.run([a.rigctl, '-m', '2', '-r', f'127.0.0.1:{RIG}', 'F', '7074000', 'f', 'm'], capture_output=True, text=True, timeout=60)
    out = (p2.stdout + p2.stderr).strip()
    wait(f'Hamlib NET rigctl on the rigctld port ({out[-80:]!r})', lambda: out.split() == ['7074000', 'PKTUSB', '3000'])
    n = len(radio())
    p2 = subprocess.run([a.rigctl, '-m', '2', '-r', f'127.0.0.1:{RIG}', 'T', '1'], capture_output=True, text=True, timeout=60)
    got = rig('T 1')
    wait(f'rigctld port never keys, even with --allow-tx ({got!r})', lambda: got == 'RPRT -11\n' and 'TX1;' not in radio()[n:])
    p = Prog(); n = len(radio())
    p.s.sendall(b'TX1;')
    wait('PTT on', lambda: 'TX1;' in radio()[n:])
    got = rig('F 7000000')
    wait(f'no QSY from the rigctld port while transmitting ({got!r})', lambda: got == 'RPRT -9\n' and 'FA007000000;' not in radio()[n:])
    p.s.close()
    wait('program gone while keyed: TX0;', lambda: 'TX0;' in radio()[n:][radio()[n:].index('TX1;'):], 1.5)

    p = Prog(); n = len(radio()); p.s.sendall(b'TX1;')
    wait('PTT on again', lambda: 'TX1;' in radio()[n:])
    stop('bridge')
    wait('bridge stopped while keyed: TX0;', lambda: 'TX0;' in radio()[n:][radio()[n:].index('TX1;'):], 1)

    open(f'{d}/bridge.log', 'w').close()
    bridge('--allow-tx')
    wait('login again', connected(1))
    p = Prog(); n = len(radio()); p.s.sendall(b'TX1;')
    wait('PTT on before the server goes', lambda: 'TX1;' in radio()[n:])
    stop('server', 9)
    time.sleep(1); n = len(radio()); server('--allow-tx')
    wait('reconnects', connected(2), 30)
    time.sleep(1.5)
    wait('not keyed again', lambda: 'TX1;' not in radio()[n:] and 'TX0;' in radio()[n:])
    wait('the program goes on without reconnecting', lambda: p.ask('FA;').startswith('FA'))

    stop('server'); server()                         # the server refuses to transmit
    wait('lost twice within 10 min: waits instead of reconnecting', lambda: 'session lost again' in text('bridge'), 15)
    time.sleep(3)
    wait('still waiting', lambda: text('bridge').count('connected to 127.0.0.1') == 2, 1)
    urllib.request.urlopen(urllib.request.Request(f'http://127.0.0.1:{WEB}/reconnect', method='POST', headers={'X-Mango-Bridge': '1'}))
    wait('"connect now" reconnects to the receive-only server', connected(3), 15)
    n = len(radio()); p.ask('TX1;')
    wait('refusal by the server is noticed', lambda: 'does not transmit' in text('bridge'))
    wait('and nothing was keyed', lambda: 'TX1;' not in radio()[n:])
finally:
    for name in list(procs):
        stop(name)
print('logs:', d)
sys.exit(f'{len(failed)} failed' if failed else 0)
