// SPDX-License-Identifier: GPL-3.0-or-later

package scu

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// Packets captured from Yaesu's software (from testclient.py selftest).
func TestEncodeCaptured(t *testing.T) {
	known := []string{
		"5a5a0e00000101a0a15e585d595a5b585956", "5a5a0e000001024042bdbbbebab9b8bbbab5",
		"5a5a0e00000103e0e31c1a1f1b18191a1b14", "5a5a0e0000010480847b7d787c7f7e7d7c73",
		"5a5a0e000001052025dadcd9dddedfdcddd2",
	}
	for i, want := range known {
		if got := hex.EncodeToString(encode(uint32(i+1), devCtrl, midHealth, make([]byte, 4))); got != want {
			t.Errorf("packet %d: got %s, want %s", i+1, got, want)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	body := bytes.Repeat([]byte("FA014074000;\x00\xff"), 50)
	dev, mid, p, err := decode(encode(77, devCAT, midData, body))
	if err != nil || dev != devCAT || mid != midData || !bytes.Equal(p, body) {
		t.Fatalf("dev %d mid %#x err %v", dev, mid, err)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(encode(1, devCAT, midData, []byte("abcd")))
	f.Fuzz(func(t *testing.T, b []byte) { decode(b) })
}
