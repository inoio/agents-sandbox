package driver

import (
	"encoding/binary"
	"strconv"
	"strings"
)

// parseLoadAverage returns the first number in text: the 1-minute load average
// from Linux's /proc/loadavg ("0.52 0.58 0.59 2/1234 5678"). It reports
// ok=false when text holds no number.
func parseLoadAverage(text string) (float64, bool) {
	for field := range strings.FieldsSeq(text) {
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="strconv.ParseFloat treats any bitSize other than 32 as 64, so 63 and 65 parse identically"
		load, err := strconv.ParseFloat(field, 64)
		if err == nil {
			return load, true
		}
	}
	return 0, false
}

// decodeDarwinLoadAverage decodes macOS's vm.loadavg: the native
// `struct loadavg { fixpt_t ldavg[3]; long fscale; }` — three uint32 load
// values (fixed-point, little-endian), then the scale. The 1-minute average is
// ldavg[0]/fscale. On 64-bit macOS the long scale is 8-byte aligned, so it sits
// at offset 16 (buffer 24 bytes); a 16-byte buffer (32-bit layout) puts it at
// offset 12. A buffer too short to hold the scale, or a zero scale, reports
// ok=false.
func decodeDarwinLoadAverage(raw []byte) (float64, bool) {
	if len(raw) < 16 {
		return 0, false
	}
	firstLoad := binary.LittleEndian.Uint32(raw[0:4])
	var scale uint64
	if len(raw) >= 24 {
		scale = binary.LittleEndian.Uint64(raw[16:24])
	} else {
		scale = uint64(binary.LittleEndian.Uint32(raw[12:16]))
	}
	if scale == 0 {
		return 0, false
	}
	return float64(firstLoad) / float64(scale), true
}
