# SPDX-License-Identifier: GPL-3.0-or-later
"""mango-remote's simulated FT-710 plus the queries that Hamlib needs (VS;, IF;)."""
import os, sys
src = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..', 'mango-remote', 'c', 'test', 'fake_radio.py')).read()
mark = "        r = None\n"
assert src.count(mark) == 1, 'fake_radio.py changed: adapt sim.py'
exec(compile(src.replace(mark, mark + """\
        if c == 'VS;': r = 'VS0;'
        if c == 'IF;': r = 'IF001%09d+000000%s00000;' % (int(val('fa.txt', '7107000')), val('md.txt', '1'))
"""), 'fake_radio.py', 'exec'))
