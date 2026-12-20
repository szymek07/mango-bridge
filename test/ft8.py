#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""FT8 through the whole chain, both ways, without a radio (Linux, PulseAudio or PipeWire).

Receive:  ft8sim -> simulated radio + mango-remote -> bridge -> virtual input -> jt9
Transmit: ft8sim -> virtual output -> bridge -> mango-remote -> file -> jt9

Usage: ft8.py --server PATH/mango-remote --bridge PATH/mango-bridge [--socat S] [--tools DIR]
--tools: directory with ft8sim, jt9, pacat (default: PATH).
"""
import argparse, array, glob, json, math, os, re, shutil, socket, subprocess, sys, tempfile, time, urllib.request, wave

ap = argparse.ArgumentParser()
ap.add_argument('--server', required=True)
ap.add_argument('--bridge', required=True)
ap.add_argument('--wrap', default='', help='program that runs the bridge, such as wine')
ap.add_argument('--socat', default='socat')
ap.add_argument('--tools', default='')
ap.add_argument('--input', default='mango_rx_mic', help='where the program listens')
ap.add_argument('--output', default='mango_tx', help='where the program plays')
ap.add_argument('--extra', nargs='*', default=[])
a = ap.parse_args()
if a.tools:
    os.environ['PATH'] = a.tools + ':' + os.environ['PATH']
here = os.path.dirname(os.path.abspath(__file__))
d = tempfile.mkdtemp(prefix='mango-ft8-')
BASE, CAT, WEB = 52100, 45321, 45322
procs = []
bad = 0


def start(name, *cmd):
    log = open(f'{d}/{name}.log', 'w')
    procs.append(subprocess.Popen(cmd, stdout=log, stderr=log, stdin=subprocess.DEVNULL))
    return procs[-1]


def check(what, ok):
    global bad
    print('ok  ' if ok else 'FAIL', what, flush=True)
    bad += not ok


def resample(x, up, down):
    """Windowed sinc, good enough for a test."""
    cut, half = min(1, up / down) * 0.95, 24
    out = []
    for n in range(len(x) * up // down):
        t = n * down / up
        i = int(t); s = 0.0
        for k in range(max(0, i - half + 1), min(len(x), i + half + 1)):
            u = t - k; w = u / half
            if abs(w) < 1:
                c = cut * (1 if u == 0 else math.sin(math.pi * cut * u) / (math.pi * cut * u))
                s += x[k] * c * (0.5 + 0.5 * math.cos(math.pi * w))
        out.append(s)
    return out


def pcm(x):
    return array.array('h', (max(-32768, min(32767, round(v))) for v in x))


def stereo(x):
    return array.array('h', (v for s in pcm(x) for v in (s, s))).tobytes()


def decode(x12k, what):
    """jt9 on 15 s pieces; the start of the recording is not known exactly."""
    best = None
    for off in range(0, max(1, len(x12k) - 12000 * 12), 12000):
        part = x12k[off:off + 180000]
        with wave.open(f'{d}/000000_000000.wav', 'wb') as w:
            w.setnchannels(1); w.setsampwidth(2); w.setframerate(12000)
            w.writeframes(pcm(part + [0] * (180000 - len(part))).tobytes())
        out = subprocess.run(['jt9', '-8', '-d', '3', '-a', d, '-t', d, f'{d}/000000_000000.wav'], capture_output=True, text=True, cwd=d).stdout
        for l in out.splitlines():
            m = re.match(r'\d+\s+(-?\d+)\s+(-?[\d.]+)\s+(\d+)\s+~\s+(.*\S)', l)
            if m and (best is None or int(m[1]) > best[0]):
                best = (int(m[1]), int(m[3]), re.sub(r'\s+a\d$', '', m[4]).strip())
    print(f'     {what}: ' + (f'{best[2]!r}, SNR {best[0]}, {best[1]} Hz' if best else 'nothing decoded'))
    return best


def generate(msg, freq, snr):
    for f in glob.glob(f'{d}/000000_*.wav'):
        os.remove(f)
    subprocess.run(['ft8sim', msg, str(freq), '0', '0', '0', '1', str(snr)], cwd=d, stdout=subprocess.DEVNULL, check=True)
    with wave.open(glob.glob(f'{d}/000000_*.wav')[0]) as w:
        return list(array.array('h', w.readframes(w.getnframes())))


PLAY = '''
import sys, time
x = open(sys.argv[1], 'rb').read(); t = time.monotonic(); i = 0
while True:
    sys.stdout.buffer.write(x[i:i + 640]); sys.stdout.buffer.flush(); i = (i + 640) % len(x)
    t += 0.01; time.sleep(max(0, t - time.monotonic()))
'''

try:
    rx, tx = generate('CQ SP1ABC JO73', 1500, -12), generate('SP1ABC DL2XYZ JO62', 1200, 20)
    want_rx, want_tx = decode(rx, 'generated for receive'), decode(tx, 'generated for transmit')
    open(f'{d}/rx.raw', 'wb').write(stereo(resample(rx, 4, 3)))
    open(f'{d}/tx.raw', 'wb').write(stereo(resample(tx, 4, 1)))
    open(f'{d}/play.py', 'w').write(PLAY)
    fd = os.open(f'{d}/cred', os.O_WRONLY | os.O_CREAT, 0o600); os.write(fd, b'tester\nsecret-123\n'); os.close(fd)

    start('socat', a.socat, f'pty,raw,echo=0,link={d}/radio', f'pty,raw,echo=0,link={d}/host'); time.sleep(1)
    start('sim', sys.executable, f'{here}/sim.py', f'{d}/radio', 'AC001;', f'{d}/radio.txt'); time.sleep(0.5)
    start('server', a.server, '--bind', '127.0.0.1', '--base-port', str(BASE), '--credentials', f'{d}/cred',
          '--cat', os.path.realpath(f'{d}/host'), '--ptt-port', '', '--baud', '115200', '--allow-tx',
          '--rec-cmd', f'exec {sys.executable} {d}/play.py {d}/rx.raw', '--play-cmd', f'exec cat >> {d}/sent.raw',
          '--mixer-cmd', '', '--alsa-card', '', '--no-scope', '--listen-port', '0', '--status-file', '', '--ctl', '')
    os.environ['SCU_USER'], os.environ['SCU_PASS'] = 'tester', 'secret-123'
    bridge = start('bridge', *([a.wrap] if a.wrap else []), a.bridge, '--host', '127.0.0.1', '--port', str(BASE), '--allow-tx',
                   '--cat-listen', f'127.0.0.1:{CAT}', '--web', f'127.0.0.1:{WEB}', *a.extra)

    def state():
        return json.load(urllib.request.urlopen(f'http://127.0.0.1:{WEB}/state', timeout=3))

    end = time.time() + 30
    while time.time() < end:
        try:
            s = state()
            if s['cat']['connected'] and s['audio']['rx_level'] > -90 and s['audio']['buffer_ms'] > 50:
                break
        except (OSError, KeyError):
            pass
        time.sleep(0.3)
    time.sleep(1)

    rec = subprocess.Popen(['pacat', '--record', f'--device={a.input}', '--raw', '--format=s16le', '--rate=12000', '--channels=1'], stdout=open(f'{d}/heard.raw', 'wb'))
    time.sleep(31); rec.terminate(); rec.wait()
    got = decode(list(array.array('h', open(f'{d}/heard.raw', 'rb').read())), 'heard by the program')
    check('receive: same message, frequency within 1 Hz, SNR within 1 dB',
          bool(got and want_rx) and got[2] == want_rx[2] and abs(got[1] - want_rx[1]) <= 1 and got[0] >= want_rx[0] - 1)
    s = state()['audio']; print('     ', {k: s[k] for k in ('rx_level', 'buffer_ms', 'drift_ppm', 'lost', 'underruns')})
    check('receive: nothing lost, no gaps', s['lost'] == 0 and s['underruns'] == 0)

    play = lambda: subprocess.Popen(['pacat', '--playback', f'--device={a.output}', '--raw', '--format=s16le', '--rate=48000', '--channels=2', f'{d}/tx.raw'])
    p = play(); time.sleep(2)
    check('transmit: no sound goes out without PTT', not os.path.exists(f'{d}/sent.raw') or os.path.getsize(f'{d}/sent.raw') == 0); p.terminate(); p.wait()
    c = socket.create_connection(('127.0.0.1', CAT)); c.sendall(b'TX1;')
    time.sleep(0.3); p = play(); time.sleep(5)
    print('     ', {k: v for k, v in state()['audio'].items() if k.startswith('tx')}, 'keyed by', state()['cat']['keyed'])
    p.wait(); time.sleep(0.3)
    c.sendall(b'TX0;'); time.sleep(1)
    raw = array.array('h', open(f'{d}/sent.raw', 'rb').read())[::2]
    check(f'transmit: {len(raw) / 16000:.1f} s reached the radio', 14.5 < len(raw) / 16000 < 17.5)
    got = decode(resample(list(raw), 3, 4), 'sent to the radio')
    check('transmit: same message, frequency within 1 Hz', bool(got and want_tx) and got[2] == want_tx[2] and abs(got[1] - want_tx[1]) <= 1)
finally:
    for p in reversed(procs):
        p.terminate()
        try:
            p.wait(8)
        except subprocess.TimeoutExpired:
            p.kill()
print('logs:', d)
sys.exit(1 if bad else 0)
