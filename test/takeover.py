#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Two bridges on one mango-remote: they must stop taking the unit from each other.

Takes about two minutes. Needs socat. Usage:
  takeover.py --server PATH/mango-remote --bridge PATH/mango-bridge [--socat S]
"""
import argparse, json, os, select, socket, subprocess, sys, tempfile, threading, time, urllib.request

ap = argparse.ArgumentParser()
ap.add_argument('--server', required=True)
ap.add_argument('--bridge', required=True)
ap.add_argument('--socat', default='socat')
a = ap.parse_args()
here = os.path.dirname(os.path.abspath(__file__))
d = tempfile.mkdtemp(prefix='mango-takeover-')
BASE, RELAY = 52100, 52200
WEB = {'a': 45801, 'b': 45802}
procs, failed = {}, []


def start(name, *cmd):
    log = open(f'{d}/{name}.log', 'a')
    procs[name] = subprocess.Popen(cmd, stdout=log, stderr=log)


def text(name):
    return open(f'{d}/{name}.log').read()


def logins():
    return text('server').count('login from')


def wait(what, cond, timeout=10):
    end = time.time() + timeout
    while time.time() < end and not cond():
        time.sleep(0.1)
    ok = cond()
    print('ok  ' if ok else 'FAIL', what, flush=True)
    if not ok:
        failed.append(what)


def relay():
    """Bridge b reaches the server through here, from 127.0.0.2: another computer to the server."""
    pairs = []
    for i in range(3):
        outer = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); outer.bind(('127.0.0.1', RELAY + i))
        inner = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); inner.bind(('127.0.0.2', 0))
        pairs.append((outer, inner, i))
    peer = {}

    def run():
        socks = {s: (o, n, i) for o, n, i in pairs for s in (o, n)}
        while True:
            for sk in select.select(list(socks), [], [])[0]:
                o, n, i = socks[sk]
                data, addr = sk.recvfrom(65536)
                if sk is o:
                    peer[i] = addr
                    n.sendto(data, ('127.0.0.1', BASE + i))
                elif i in peer:
                    o.sendto(data, peer[i])
    threading.Thread(target=run, daemon=True).start()


def bridge(name):
    port = BASE if name == 'a' else RELAY
    start(name, a.bridge, '--host', '127.0.0.1', '--port', str(port), '--credentials', f'{d}/cred', '--no-audio',
          '--cat-listen', f'127.0.0.1:{45330 + WEB[name] % 10}', '--rigctld-listen', '', '--web', f'127.0.0.1:{WEB[name]}')


def page(name, path=None):
    url = f'http://127.0.0.1:{WEB[name]}'
    if path:
        r = urllib.request.Request(url + path, method='POST', headers={'X-Mango-Bridge': '1'})
        return urllib.request.urlopen(r).status
    return json.load(urllib.request.urlopen(url + '/state'))['link']


try:
    fd = os.open(f'{d}/cred', os.O_WRONLY | os.O_CREAT, 0o600)
    os.write(fd, b'tester\nsecret-123\n'); os.close(fd)
    start('socat', a.socat, f'pty,raw,echo=0,link={d}/radio', f'pty,raw,echo=0,link={d}/host')
    time.sleep(1)
    start('sim', sys.executable, os.path.join(here, 'sim.py'), f'{d}/radio', 'AC001;', f'{d}/radio.txt')
    time.sleep(0.5)
    start('server', a.server, '--bind', '127.0.0.1', '--base-port', str(BASE), '--credentials', f'{d}/cred',
          '--cat', os.path.realpath(f'{d}/host'), '--ptt-port', '', '--baud', '115200', '--rec-cmd', 'sleep 1000',
          '--play-cmd', 'cat >/dev/null', '--mixer-cmd', '', '--alsa-card', '', '--no-scope', '--listen-port', '0',
          '--status-file', '', '--ctl', '')
    time.sleep(0.5)

    relay()
    bridge('a')
    wait('bridge a connects', lambda: page('a')['state'] == 'connected')
    bridge('b')                                     # takes the unit over
    wait('a loses it once and tries again soon', lambda: 'next attempt in 2 s' in text('a'), 15)
    wait('one of them backs off after the second loss',
         lambda: 'session lost again' in text('a') + text('b'), 30)
    waiting = 'a' if 'session lost again' in text('a') else 'b'
    other = 'b' if waiting == 'a' else 'a'
    wait(f'{waiting} shows the wait on its page', lambda: page(waiting)['state'] == 'waiting' and page(waiting)['seconds_left'] > 60)
    time.sleep(3)
    n = logins()
    time.sleep(40)
    wait(f'no more takeovers for 40 s ({logins() - n} logins)', lambda: logins() == n, 1)
    wait(f'{other} keeps the unit', lambda: page(other)['state'] == 'connected')

    page(waiting, '/reconnect')                     # the operator wants it back
    wait(f'"connect now" on {waiting}', lambda: 'connecting now' in text(waiting) and page(waiting)['state'] == 'connected', 15)
    wait(f'{other} backs off in turn', lambda: 'session lost again' in text(other), 15)
    page(other, '/reconnect')
    wait(f'{waiting} gives up after the third loss', lambda: 'Not connecting again by itself' in text(waiting), 15)
    wait(f'{waiting} says so on its page', lambda: page(waiting)['state'] == 'stopped')
    n = logins(); time.sleep(15)
    wait('and stays away', lambda: logins() == n, 1)
finally:
    for p in procs.values():
        p.terminate()
        p.wait(5)
print('logs:', d)
sys.exit(f'{len(failed)} failed' if failed else 0)
