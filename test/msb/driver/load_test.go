package driver

import (
	"encoding/binary"
	"testing"
)

func TestParseLoadAverage(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want float64
		ok   bool
	}{
		{"linux /proc/loadavg", "0.52 0.58 0.59 2/1234 5678", 0.52, true},
		{"empty", "", 0, false},
		{"no number", "no numbers here", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseLoadAverage(tc.text)
			if ok != tc.ok || got != tc.want {
				t.Errorf("parseLoadAverage(%q) = %v, %v; want %v, %v", tc.text, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// darwinLoadavg builds macOS's binary `struct loadavg`: three little-endian
// uint32 load values (the first at the fixed-point value firstLoad), then the
// scale at scaleOffset (16 for the 64-bit layout, 12 for the 32-bit one).
func darwinLoadavg(firstLoad uint32, scale uint64, width int) []byte {
	raw := make([]byte, width)
	binary.LittleEndian.PutUint32(raw[0:4], firstLoad)
	if width >= 24 {
		binary.LittleEndian.PutUint64(raw[16:24], scale)
	} else {
		binary.LittleEndian.PutUint32(raw[12:16], uint32(scale))
	}
	return raw
}

func TestDecodeDarwinLoadAverage(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want float64
		ok   bool
	}{
		{"64-bit layout", darwinLoadavg(3*65536, 65536, 24), 3, true},
		{"32-bit layout", darwinLoadavg(2*65536, 65536, 16), 2, true},
		{"23 bytes still takes the 32-bit offset", darwinLoadavg(2*65536, 65536, 23), 2, true},
		{"zero scale", darwinLoadavg(65536, 0, 24), 0, false},
		{"15 bytes is too short for the scale", make([]byte, 15), 0, false},
		{"too short", []byte{0, 0, 0, 0}, 0, false},
		{"empty", nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := decodeDarwinLoadAverage(tc.raw)
			if ok != tc.ok || got != tc.want {
				t.Errorf("decodeDarwinLoadAverage(%v) = %v, %v; want %v, %v", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}
