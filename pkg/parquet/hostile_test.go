package parquet

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

// The pages of these tests are put together by hand, as no writer would: what they are about is a file made to do harm.

func thriftNumber(value int) []byte {
	zigzag := uint64(value<<1) ^ uint64(value>>63) //nolint:gosec // The bits of a signed number.

	var encoded []byte
	for zigzag >= 0x80 {
		encoded = append(encoded, byte(zigzag)|0x80)
		zigzag >>= 7
	}

	return append(encoded, byte(zigzag))
}

// thriftNumbers is a structure whose fields, numbered from one, are the given numbers.
func thriftNumbers(values ...int) []byte {
	var encoded []byte
	for _, value := range values {
		encoded = append(encoded, 0x15)
		encoded = append(encoded, thriftNumber(value)...)
	}

	return append(encoded, 0x00)
}

// page is a page's header and what follows it. The description is the header that is the page kind's own, a structure at the field of the given number.
func page(kind int, uncompressedSize int, field int, description []byte, body []byte) []byte {
	encoded := thriftNumbers(kind, uncompressedSize, len(body))
	encoded = encoded[:len(encoded)-1]
	encoded = append(encoded, byte(field-3)<<4|thriftStruct) //nolint:gosec // A field's number, less than sixteen.
	encoded = append(encoded, description...)
	encoded = append(encoded, 0x00)

	return append(encoded, body...)
}

func dictionaryPage(values int, uncompressedSize int, body []byte) []byte {
	return page(pageDictionary, uncompressedSize, 7, thriftNumbers(values, int(Plain)), body)
}

func dataPage(values int, encoding Encoding, uncompressedSize int, body []byte) []byte {
	return page(pageData, uncompressedSize, 5, thriftNumbers(values, int(encoding), int(RLE), int(RLE)), body)
}

func dataPageV2(values int, nulls int, encoding Encoding, definitionLength int, uncompressedSize int, body []byte) []byte {
	return page(pageDataV2, uncompressedSize, 8, thriftNumbers(values, nulls, values, int(encoding), definitionLength, 0), body)
}

func TestPagesMadeByHand(t *testing.T) {
	t.Parallel()

	letters := &Column{Name: "letters", Type: FixedLenByteArray, TypeLength: 1}
	numbers := &Column{Name: "numbers", Type: Int32, Optional: true, maxDefinition: 1}
	flags := &Column{Name: "flags", Type: Boolean}
	maybe := &Column{Name: "maybe", Type: Boolean, Optional: true, maxDefinition: 1}

	// One row, the last of the dictionary's eight letters: an index of three bits, repeated once.
	eight := []byte("abcdefgh")
	lastLetter := dataPage(1, RLEDictionary, 3, []byte{3, 0x02, 0x07})

	testCases := []struct {
		name        string
		column      *Column
		codec       Codec
		rows        int
		maxRows     int64
		maxPageSize int64
		pages       [][]byte
		want        *Values
		err         error
	}{
		{
			name:    "a dictionary with values no row uses",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{dictionaryPage(8, 8, eight), lastLetter},
			want:    &Values{Type: FixedLenByteArray, ByteArrays: [][]byte{[]byte("h")}},
		},
		{
			name:    "a dictionary of more values than rows are allowed",
			column:  letters,
			rows:    1,
			maxRows: 7,
			pages:   [][]byte{dictionaryPage(8, 8, eight), lastLetter},
			err:     ErrUnsupported,
		},
		{
			name:        "a page larger than is allowed",
			column:      letters,
			rows:        1,
			maxRows:     8,
			maxPageSize: 7,
			pages:       [][]byte{dictionaryPage(8, 8, eight), lastLetter},
			err:         ErrUnsupported,
		},
		{
			name:    "a dictionary of booleans",
			column:  flags,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{dictionaryPage(1, 1, []byte{1}), dataPage(1, RLEDictionary, 3, []byte{1, 0x02, 0x00})},
			err:     ErrUnsupported,
		},
		{
			// Were it decompressed, it would be refused: it is no gzip.
			name:    "a page of no values is not decompressed",
			column:  letters,
			codec:   Gzip,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{dataPage(0, Plain, 1<<20, []byte("no gzip")), dataPage(1, Plain, 1, gzipped(t, []byte("z")))},
			want:    &Values{Type: FixedLenByteArray, ByteArrays: [][]byte{[]byte("z")}},
		},
		{
			name:    "a page of the second version with no values is not decompressed",
			column:  numbers,
			codec:   Gzip,
			rows:    1,
			maxRows: 8,
			pages: [][]byte{
				dataPageV2(0, 0, Plain, 0, 1<<20, []byte("no gzip")),
				dataPageV2(1, 0, Plain, 2, 6, append([]byte{0x02, 0x01}, gzipped(t, []byte{7, 0, 0, 0})...)),
			},
			want: &Values{Type: Int32, Int32s: []int32{7}},
		},
		{
			// Two rows with no value: the levels are a run of two zeros, and nothing is written after them.
			name:    "a page of the second version with nothing but nulls",
			column:  numbers,
			codec:   Snappy,
			rows:    2,
			maxRows: 8,
			pages:   [][]byte{dataPageV2(2, 2, Plain, 2, 2, []byte{0x04, 0x00})},
			want:    &Values{Type: Int32, Null: []bool{true, true}, Int32s: []int32{0, 0}},
		},
		{
			name:    "a page of the second version whose levels are longer than it",
			column:  numbers,
			rows:    2,
			maxRows: 8,
			pages:   [][]byte{dataPageV2(2, 2, Plain, 3, 2, []byte{0x04, 0x00})},
			err:     ErrMalformed,
		},
		{
			name:    "a page of the second version that is not compressed in a column that is",
			column:  numbers,
			codec:   Snappy,
			rows:    1,
			maxRows: 8,
			pages: [][]byte{page(
				pageDataV2, 6, 8,
				append(bytes.TrimSuffix(thriftNumbers(1, 0, 1, int(Plain), 2, 0), []byte{0x00}), 0x12, 0x00),
				[]byte{0x02, 0x01, 7, 0, 0, 0},
			)},
			want: &Values{Type: Int32, Int32s: []int32{7}},
		},
		{
			// The levels, their length first, and no values at all.
			name:    "booleans as runs with nothing but nulls",
			column:  maybe,
			rows:    2,
			maxRows: 8,
			pages:   [][]byte{dataPage(2, RLE, 6, []byte{2, 0, 0, 0, 0x04, 0x00})},
			want:    &Values{Type: Boolean, Null: []bool{true, true}, Booleans: []bool{false, false}},
		},
		{
			name:    "booleans as runs",
			column:  maybe,
			rows:    3,
			maxRows: 8,
			pages:   [][]byte{dataPage(3, RLE, 12, []byte{2, 0, 0, 0, 0x03, 0b101, 2, 0, 0, 0, 0x04, 0x01})},
			want:    &Values{Type: Boolean, Null: []bool{false, true, false}, Booleans: []bool{true, false, true}},
		},
		{
			name:    "a data page described as a dictionary is",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{page(pageData, 1, 7, thriftNumbers(1, int(Plain)), []byte("z"))},
			err:     ErrMalformed,
		},
		{
			name:    "a dictionary described as a data page is",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{page(pageDictionary, 8, 5, thriftNumbers(8, int(Plain), int(RLE), int(RLE)), eight), lastLetter},
			err:     ErrMalformed,
		},
		{
			name:    "a page of the second version described as one of the first is",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{page(pageDataV2, 1, 5, thriftNumbers(1, int(Plain), int(RLE), int(RLE)), []byte("z"))},
			err:     ErrMalformed,
		},
		{
			name:    "a page of more values than rows are left",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{dataPage(2, Plain, 2, []byte("ab"))},
			err:     ErrMalformed,
		},
		{
			name:    "pages that end before the rows do",
			column:  letters,
			rows:    3,
			maxRows: 8,
			pages:   [][]byte{dataPage(2, Plain, 2, []byte("ab"))},
			err:     ErrMalformed,
		},
		{
			name:    "a second dictionary",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{dictionaryPage(8, 8, eight), dictionaryPage(8, 8, eight), lastLetter},
			err:     ErrMalformed,
		},
		{
			name:    "an index past the dictionary",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{dictionaryPage(7, 7, eight[:7]), lastLetter},
			err:     ErrMalformed,
		},
		{
			name:    "a kind of page from after this was written is passed over",
			column:  letters,
			rows:    1,
			maxRows: 8,
			pages:   [][]byte{page(9, 3, 9, thriftNumbers(1), []byte("???")), page(pageIndex, 2, 6, thriftNumbers(), []byte("??")), dataPage(1, Plain, 1, []byte("z"))},
			want:    &Values{Type: FixedLenByteArray, ByteArrays: [][]byte{[]byte("z")}},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			maxPageSize := testCase.maxPageSize
			if maxPageSize == 0 {
				maxPageSize = DefaultMaxPageSize
			}

			reader := &chunkReader{
				column:      testCase.column,
				chunk:       &ColumnChunk{Codec: testCase.codec},
				rows:        testCase.rows,
				maxRows:     testCase.maxRows,
				maxPageSize: maxPageSize,
			}

			got, err := reader.read(slices.Concat(testCase.pages...))
			if !errors.Is(err, testCase.err) {
				t.Fatalf("error %v, want %v", err, testCase.err)
			}
			if testCase.want != nil && !sameValues(got, testCase.want) {
				t.Errorf("values %+v, want %+v", got, testCase.want)
			}
		})
	}
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()

	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	return buffer.Bytes()
}

func sameValues(a *Values, b *Values) bool {
	if a == nil || b == nil {
		return a == b
	}

	return a.Type == b.Type && slices.Equal(a.Null, b.Null) && slices.Equal(a.Int32s, b.Int32s) && slices.Equal(a.Booleans, b.Booleans) && len(a.ByteArrays) == len(b.ByteArrays) &&
		bytes.Equal(bytes.Join(a.ByteArrays, []byte{0}), bytes.Join(b.ByteArrays, []byte{0}))
}

// TestCountsBeyondAnIntOf32Bits holds what a platform of 32 bits would get wrong: the sums are done where they cannot wrap. Run it there with GOARCH=386.
func TestCountsBeyondAnIntOf32Bits(t *testing.T) {
	t.Parallel()

	t.Run("packed values whose bits are more than an int holds", func(t *testing.T) {
		t.Parallel()

		// A run of 1<<23 groups of eight values of 32 bits, and four bytes of them.
		if _, err := decodeHybrid(nil, []byte{0x81, 0x80, 0x80, 0x08, 1, 2, 3, 4}, 32, 1<<26); !errors.Is(err, ErrMalformed) {
			t.Errorf("error %v, want malformed data", err)
		}
	})

	t.Run("as many booleans as an int holds", func(t *testing.T) {
		t.Parallel()

		if _, err := plainBooleans(nil, []byte{0xff}, math.MaxInt32); !errors.Is(err, ErrMalformed) {
			t.Errorf("error %v, want malformed data", err)
		}
	})

	t.Run("a row group of more rows than an int holds", func(t *testing.T) {
		t.Parallel()

		file := openFixture(t, "arrow_small.parquet")
		file.MaxRowGroupRows = math.MaxInt64
		file.RowGroups[0].NumRows = math.MaxInt32 + 1
		file.RowGroups[0].Chunks[0].NumValues = math.MaxInt32 + 1

		if _, err := file.ReadColumn(0, 0); !errors.Is(err, ErrUnsupported) {
			t.Errorf("error %v, want what is unsupported", err)
		}
	})
}

func TestAnEncryptedFileWhoseMetadataReads(t *testing.T) {
	t.Parallel()

	t.Run("the file says how it is encrypted", func(t *testing.T) {
		t.Parallel()

		// A file as it is, and then field 8 of its metadata, numbered in full: a structure with nothing in it.
		whole := fixture(t, "arrow_small.parquet")
		length := int(binary.LittleEndian.Uint32(whole[len(whole)-8:]))
		footer := whole[len(whole)-8-length : len(whole)-8]

		if _, err := decodeFile(footer); err != nil {
			t.Fatalf("decode file: %v", err)
		}

		encrypted := slices.Concat(footer[:len(footer)-1], []byte{0x0c, 0x10, 0x00, 0x00})
		if _, err := decodeFile(encrypted); !errors.Is(err, ErrUnsupported) {
			t.Errorf("error %v, want what is unsupported", err)
		}
	})

	t.Run("a column says how it is encrypted", func(t *testing.T) {
		t.Parallel()

		// Field 3, the column's description, and field 8.
		plain := []byte{0x3c, 0x00, 0x00}
		if _, err := decodeColumnChunk(&thriftReader{data: plain}); err != nil {
			t.Fatalf("decode column chunk: %v", err)
		}

		encrypted := []byte{0x3c, 0x00, 0x5c, 0x00, 0x00}
		if _, err := decodeColumnChunk(&thriftReader{data: encrypted}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("error %v, want what is unsupported", err)
		}
	})
}

func TestErrorsAreAFilesFault(t *testing.T) {
	t.Parallel()

	if !errors.Is(ErrMalformed, altshiftErrors.ErrParseError) {
		t.Error("malformed data is no parse error")
	}
	if !errors.Is(ErrUnsupported, altshiftErrors.ErrValidationError) {
		t.Error("what is unsupported is no validation error")
	}
	if errors.Is(ErrMalformed, ErrUnsupported) || errors.Is(ErrUnsupported, ErrMalformed) {
		t.Error("the two errors are taken for one another")
	}
}

func fuzzSeeds(f *testing.F) {
	f.Helper()

	for _, name := range []string{"arrow_small.parquet", "arrow_empty.parquet", "arrow_delta.parquet", "arrow_zstd.parquet"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatalf("read file: %v", err)
		}
		f.Add(data)
	}
}

// FuzzRead reads whatever it is given as a file: it must end, with an error or with a value for every row.
func FuzzRead(f *testing.F) {
	fuzzSeeds(f)

	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:len(data):len(data)]

		file, err := Open(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return
		}
		file.MaxRowGroupRows = 1 << 12
		file.MaxPageSize = 1 << 20

		for group := range min(len(file.RowGroups), 4) {
			for column := range min(len(file.Columns), 32) {
				values, err := file.ReadColumn(group, column)
				if err != nil {
					continue
				}
				if int64(values.Len()) != file.RowGroups[group].NumRows || (values.Null != nil && len(values.Null) != values.Len()) {
					t.Fatalf("%d values and %d nulls for %d rows", values.Len(), len(values.Null), file.RowGroups[group].NumRows)
				}
			}
		}
	})
}

func FuzzDecodeHybrid(f *testing.F) {
	f.Add([]byte{0x03, 0x88, 0xc6, 0xfa}, 3, 8)
	f.Add([]byte{0x0a, 0x03}, 2, 5)
	f.Add([]byte{0x81, 0x80, 0x80, 0x08, 1, 2, 3, 4}, 32, 1<<12)

	f.Fuzz(func(t *testing.T, data []byte, width int, count int) {
		data = data[:len(data):len(data)]

		if count < 0 || count > 1<<16 {
			return
		}

		values, err := decodeHybrid(nil, data, width, count)
		if err != nil {
			return
		}
		if len(values) != count {
			t.Fatalf("%d values, want %d", len(values), count)
		}
		for _, value := range values {
			if width < 32 && value >= 1<<width {
				t.Fatalf("%d in %d bits", value, width)
			}
		}
	})
}
