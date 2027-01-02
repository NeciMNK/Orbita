package tgbot

import (
	"bytes"
	"strings"
	"testing"
)

// readQR decodes the text of a symbol without errors, following the standard from the other side:
// it takes the mask from the format bits and checks every block against its error correction.
func readQR(t *testing.T, q *qrCode) string {
	t.Helper()
	format := 0
	for i, at := range [][2]int{{8, 0}, {8, 1}, {8, 2}, {8, 3}, {8, 4}, {8, 5}, {8, 7}, {8, 8}, {7, 8}, {5, 8}, {4, 8}, {3, 8}, {2, 8}, {1, 8}, {0, 8}} {
		if q.dark[at[1]][at[0]] {
			format |= 1 << i
		}
	}
	mask := (format ^ 0x5412) >> 10 & 7
	if format != qrFormat(mask) {
		t.Fatalf("damaged format bits %015b", format)
	}
	v := qrVersions[(q.size-17)/4-1]
	raw, i := make([]byte, v.data+v.ecc*v.blocks), 0
	q.each(func(x, y int) {
		if i < 8*len(raw) && q.dark[y][x] != qrMasks[mask](x, y) {
			raw[i/8] |= 0x80 >> (i % 8)
		}
		i++
	})
	if rest := i - 8*len(raw); rest != 0 && rest != 7 {
		t.Fatalf("size %d has %d modules too many", q.size, rest)
	}
	var data []byte
	for b := range v.blocks {
		var block, check []byte
		for j := b; j < len(raw); j += v.blocks {
			if j < v.data {
				block = append(block, raw[j])
			} else {
				check = append(check, raw[j])
			}
		}
		if !bytes.Equal(reedSolomon(block, v.ecc), check) {
			t.Fatalf("size %d: block %d has a wrong error correction", q.size, b)
		}
		data = append(data, block...)
	}
	if data[0]>>4 != 4 {
		t.Fatal("not in byte mode")
	}
	out := make([]byte, int(data[0]&15)<<4|int(data[1]>>4))
	for j := range out {
		out[j] = data[j+1]<<4 | data[j+2]>>4
	}
	return string(out)
}

func TestQR(t *testing.T) {
	// The capacities of level L from the standard are the limits between the versions.
	for i, limit := range []int{17, 32, 53, 78, 106, 134} {
		for _, n := range []int{limit - 1, limit} {
			text := strings.Repeat("https://sub.example.com/", 6)[:n]
			q, err := encodeQR(text)
			if err != nil || q.size != 21+4*i {
				t.Fatalf("%d bytes: unexpected size (%v)", n, err)
			}
			if got := readQR(t, q); got != text {
				t.Errorf("got %q, want %q", got, text)
			}
		}
	}
	if _, err := qrPNG(strings.Repeat("a", 135)); err == nil {
		t.Error("a text that does not fit was accepted")
	}
}

// TestQRVectors uses published examples, so that encoder and reader cannot share a mistake.
func TestQRVectors(t *testing.T) {
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17} // "HELLO WORLD", 1-M
	if got := reedSolomon(data, 10); !bytes.Equal(got, []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}) {
		t.Errorf("unexpected error correction: %v", got)
	}
	for mask, want := range map[int]int{0: 0b111011111000100, 4: 0b110011000101111, 7: 0b110100101110110} {
		if got := qrFormat(mask); got != want {
			t.Errorf("mask %d: got %015b, want %015b", mask, got, want)
		}
	}
}
