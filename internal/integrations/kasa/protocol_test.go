package kasa

import (
	"encoding/binary"
	"testing"
)

// TestCipherRoundTrip locks the autokey XOR in both framings. A real Kasa device
// is the ultimate check, but this catches a broken cipher without one on the LAN.
func TestCipherRoundTrip(t *testing.T) {
	msg := queryInfo

	// UDP: header-less.
	if got := decrypt(encryptUDP(msg)); got != msg {
		t.Fatalf("udp round-trip: got %q want %q", got, msg)
	}

	// TCP: 4-byte length prefix, then the same ciphertext.
	framed := encryptTCP(msg)
	if n := binary.BigEndian.Uint32(framed[:4]); int(n) != len(msg) {
		t.Fatalf("tcp length header = %d, want %d", n, len(msg))
	}
	if got := decrypt(framed[4:]); got != msg {
		t.Fatalf("tcp round-trip: got %q want %q", got, msg)
	}

	// First ciphertext byte must be plain[0] ^ 0xAB (known-answer, not just self-consistent).
	if framed[4] != msg[0]^0xAB {
		t.Fatalf("first cipher byte = %#x, want %#x", framed[4], msg[0]^0xAB)
	}
}

func TestOnOffCmd(t *testing.T) {
	if c := onOffCmd("plug", true); c != `{"system":{"set_relay_state":{"state":1}}}` {
		t.Fatalf("plug on: %s", c)
	}
	if c := onOffCmd("bulb", false); c != `{"smartlife.iot.smartbulb.lightingservice":{"transition_light_state":{"on_off":0}}}` {
		t.Fatalf("bulb off: %s", c)
	}
}
