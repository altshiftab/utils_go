package snappy

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

// TestDecodeBlocksOfAnotherWriter reads what pyarrow compressed: testdata is written by pkg/parquet/testdata/generate.py.
func TestDecodeBlocksOfAnotherWriter(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
	}{
		{name: "text"},
		{name: "noise"},
		{name: "run"},
		{name: "empty"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			want, err := os.ReadFile(filepath.Join("testdata", testCase.name+".bin"))
			if err != nil {
				t.Fatalf("read file: %v", err)
			}
			block, err := os.ReadFile(filepath.Join("testdata", testCase.name+".snappy"))
			if err != nil {
				t.Fatalf("read file: %v", err)
			}

			length, err := DecodedLength(block)
			if err != nil || length != len(want) {
				t.Fatalf("decoded length %d, %v, want %d", length, err, len(want))
			}

			got, err := Decode(nil, block)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%d bytes decoded that are not the %d compressed", len(got), len(want))
			}
		})
	}
}

func TestDecode(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("0123456789", 7)

	testCases := []struct {
		name  string
		block []byte
		want  string
		err   error
	}{
		{name: "nothing", block: []byte{0x00}, want: ""},
		{name: "a literal", block: []byte{0x03, 0x08, 'a', 'b', 'c'}, want: "abc"},
		{name: "a literal with its length in a byte", block: append([]byte{0x46, 0xf0, 0x45}, long...), want: long},
		{name: "a literal with its length in two bytes", block: append([]byte{0x46, 0xf4, 0x45, 0x00}, long...), want: long},
		{name: "a literal with its length in four bytes", block: append([]byte{0x46, 0xfc, 0x45, 0x00, 0x00, 0x00}, long...), want: long},
		{name: "a copy with a short offset", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x01, 0x04}, want: "abcdabcd"},
		{name: "a copy with an offset of two bytes", block: []byte{0x07, 0x0c, 'a', 'b', 'c', 'd', 0x0a, 0x03, 0x00}, want: "abcdbcd"},
		{name: "a copy with an offset of four bytes", block: []byte{0x06, 0x0c, 'a', 'b', 'c', 'd', 0x07, 0x04, 0x00, 0x00, 0x00}, want: "abcdab"},
		{name: "a copy that reads what it writes", block: []byte{0x0a, 0x04, 'a', 'b', 0x1e, 0x02, 0x00}, want: "ababababab"},
		{name: "a copy of one byte many times", block: []byte{0x08, 0x00, 'z', 0x1a, 0x01, 0x00}, want: "zzzzzzzz"},
		{name: "a short offset with high bits", block: append(append([]byte{0x88, 0x02, 0xf4, 0x03, 0x01}, strings.Repeat("ab", 130)...), 0x21, 0x04), want: strings.Repeat("ab", 130) + "abab"},

		{name: "no block", block: nil, err: ErrMalformed},
		{name: "a length that never ends", block: []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, err: ErrMalformed},
		{name: "a length beyond 32 bits", block: []byte{0xff, 0xff, 0xff, 0xff, 0x7f}, err: ErrMalformed},
		{name: "a length no block of its size can reach", block: []byte{0xff, 0xff, 0xff, 0x7f, 0x00, 'a'}, err: ErrMalformed},
		{name: "less than the length says", block: []byte{0x04, 0x08, 'a', 'b', 'c'}, err: ErrMalformed},
		{name: "more than the length says", block: []byte{0x02, 0x08, 'a', 'b', 'c'}, err: ErrMalformed},
		{name: "a literal cut short", block: []byte{0x03, 0x08, 'a', 'b'}, err: ErrMalformed},
		{name: "a literal whose length is cut short", block: []byte{0x46, 0xf4, 0x45}, err: ErrMalformed},
		{name: "a literal longer than the block says it is", block: []byte{0x03, 0xfc, 0xff, 0xff, 0xff, 0xff, 'a'}, err: ErrMalformed},
		{name: "a copy from nowhere", block: []byte{0x04, 0x01, 0x01}, err: ErrMalformed},
		{name: "a copy from itself", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x01, 0x00}, err: ErrMalformed},
		{name: "a copy from before the block", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x01, 0x05}, err: ErrMalformed},
		{name: "a copy from far before the block", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x0f, 0xff, 0xff, 0xff, 0xff}, err: ErrMalformed},
		{name: "a copy past the length", block: []byte{0x06, 0x0c, 'a', 'b', 'c', 'd', 0x01, 0x04}, err: ErrMalformed},
		{name: "a copy cut short", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x01}, err: ErrMalformed},
		{name: "a copy of two bytes cut short", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x0e, 0x04}, err: ErrMalformed},
		{name: "a copy of four bytes cut short", block: []byte{0x08, 0x0c, 'a', 'b', 'c', 'd', 0x0f, 0x04, 0x00, 0x00}, err: ErrMalformed},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := Decode(nil, testCase.block)
			if !errors.Is(err, testCase.err) {
				t.Fatalf("error %v, want %v", err, testCase.err)
			}
			if string(got) != testCase.want {
				t.Errorf("decoded %q, want %q", got, testCase.want)
			}
		})
	}
}

// TestALengthOutOfReachTakesNoMemory decodes blocks that say they hold far more than their bytes could: they are refused before the space is made.
//
//nolint:paralleltest // It measures what the process allocates, which tests beside it would add to.
func TestALengthOutOfReachTakesNoMemory(t *testing.T) {
	block := []byte{0xff, 0xff, 0xff, 0x7f, 0x00, 'a'}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	for range 10 {
		if _, err := Decode(nil, block); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error %v, want malformed data", err)
		}
	}

	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Errorf("%d bytes allocated for blocks of %d", allocated, len(block))
	}
}

func TestDecodeUsesTheSpaceItIsGiven(t *testing.T) {
	t.Parallel()

	block := []byte{0x03, 0x08, 'a', 'b', 'c'}

	testCases := []struct {
		name        string
		destination []byte
		reused      bool
	}{
		{name: "enough", destination: make([]byte, 0, 8), reused: true},
		{name: "exactly enough", destination: make([]byte, 3), reused: true},
		{name: "too little", destination: make([]byte, 2), reused: false},
		{name: "none", destination: nil, reused: false},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := Decode(testCase.destination, block)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if string(got) != "abc" {
				t.Errorf("decoded %q", got)
			}

			reused := cap(testCase.destination) > 0 && &got[0] == &testCase.destination[:1][0]
			if reused != testCase.reused {
				t.Errorf("the space given was used: %t, want %t", reused, testCase.reused)
			}
		})
	}
}

// TestADamagedBlockIsRefusedOrDecoded changes every byte of a block in turn: reading must end, and never with more than the block says.
func TestADamagedBlockIsRefusedOrDecoded(t *testing.T) {
	t.Parallel()

	whole, err := os.ReadFile(filepath.Join("testdata", "text.snappy"))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}

	for position := range whole {
		for _, change := range []byte{whole[position] ^ 0xff, whole[position] ^ 0x01, whole[position] + 1, 0, 0xff} {
			block := bytes.Clone(whole)
			block[position] = change

			got, err := Decode(nil, block)
			if err != nil {
				continue
			}
			if length, _ := DecodedLength(block); len(got) != length {
				t.Fatalf("byte %d as %#x: %d bytes where the block says %d", position, change, len(got), length)
			}
		}
	}

	for length := range whole {
		if _, err := Decode(nil, whole[:length]); err == nil {
			t.Fatalf("the first %d bytes decoded", length)
		}
	}
}

// FuzzDecode decodes whatever it is given: it must end, with an error or with as many bytes as the block says.
func FuzzDecode(f *testing.F) {
	for _, name := range []string{"text", "noise", "empty"} {
		block, err := os.ReadFile(filepath.Join("testdata", name+".snappy"))
		if err != nil {
			f.Fatalf("read file: %v", err)
		}
		f.Add(block)
	}

	f.Fuzz(func(t *testing.T, block []byte) {
		block = block[:len(block):len(block)]

		decoded, err := Decode(nil, block)
		if err != nil {
			return
		}
		if length, err := DecodedLength(block); err != nil || length != len(decoded) {
			t.Fatalf("%d bytes where the block says %d, %v", len(decoded), length, err)
		}
	})
}

func TestMalformedIsAParseError(t *testing.T) {
	t.Parallel()

	if !errors.Is(ErrMalformed, altshiftErrors.ErrParseError) {
		t.Error("malformed data is no parse error")
	}
}
