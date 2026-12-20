// SPDX-License-Identifier: GPL-3.0-or-later

// Package scu is a client for the SCU-LAN10 network protocol, as spoken by
// Yaesu's unit and by mango-remote. The protocol follows mango-remote's
// testclient.py.
package scu

import (
	"encoding/binary"
	"fmt"
)

// Channels (UDP base port + offset) and their device numbers.
const (
	portCtrl  = 0
	portCAT   = 1
	portAudio = 2

	devCtrl  = 0
	devCAT   = 1
	devAudio = 2
)

// Message ids; a reply carries id | midAck.
const (
	midLogin   = 0x101
	midLogout  = 0x102
	midOpen    = 0x103
	midConnect = 0x104
	midData    = 0x105
	midHealth  = 0x107
	midAck     = 0x80
)

const headerLen = 8

func xorshift(x uint32) uint32 {
	x ^= x << 13
	x ^= x >> 17
	x ^= x << 15
	return x
}

func scramble(b []byte, key uint16) {
	k := byte(key) ^ byte(key>>8)
	for i := range b {
		b[i] ^= byte(-i) ^ k
	}
}

// encode builds one datagram. counter must differ from packet to packet.
func encode(counter uint32, dev, mid uint16, payload []byte) []byte {
	key := uint16(xorshift(counter))
	p := make([]byte, headerLen+6+len(payload))
	le := binary.LittleEndian
	le.PutUint16(p[0:], 0x5A5A)
	le.PutUint16(p[2:], uint16(6+len(payload)+4))
	le.PutUint16(p[4:], 0x0100)
	le.PutUint16(p[6:], key)
	le.PutUint16(p[8:], dev)
	le.PutUint16(p[10:], mid)
	le.PutUint16(p[12:], uint16(len(payload)))
	copy(p[14:], payload)
	scramble(p[headerLen:], key)
	return p
}

// decode parses one datagram; pkt is left unchanged.
func decode(pkt []byte) (dev, mid uint16, payload []byte, err error) {
	le := binary.LittleEndian
	if len(pkt) < headerLen+6 {
		return 0, 0, nil, fmt.Errorf("packet too short (%d bytes)", len(pkt))
	}
	if le.Uint16(pkt) != 0x5A5A {
		return 0, 0, nil, fmt.Errorf("bad magic %#04x", le.Uint16(pkt))
	}
	if int(le.Uint16(pkt[2:])) != len(pkt)-4 {
		return 0, 0, nil, fmt.Errorf("length field %d in a packet of %d bytes", le.Uint16(pkt[2:]), len(pkt))
	}
	inner := append([]byte(nil), pkt[headerLen:]...)
	scramble(inner, le.Uint16(pkt[6:]))
	n := int(le.Uint16(inner[4:]))
	if n > len(inner)-6 {
		return 0, 0, nil, fmt.Errorf("payload length %d exceeds the packet", n)
	}
	return le.Uint16(inner), le.Uint16(inner[2:]), inner[6 : 6+n], nil
}
