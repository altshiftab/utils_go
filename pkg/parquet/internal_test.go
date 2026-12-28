package parquet

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"testing"
)

// pageKinds walks the pages of a column's chunk and tells, for each, its kind and the encoding of its values.
func pageKinds(t *testing.T, data []byte, chunk *ColumnChunk) [][2]int {
	t.Helper()

	offset, length := chunk.Range()

	var kinds [][2]int
	for position := offset; position < offset+length; {
		header, size, err := decodePageHeader(data[position : offset+length])
		if err != nil {
			t.Fatalf("decode page header: %v", err)
		}
		kinds = append(kinds, [2]int{header.kind, int(header.encoding)})
		position += int64(size + header.compressedSize)
	}

	return kinds
}

// TestTheFixturesHoldWhatTheyAreFor keeps the fixtures honest: a writer's defaults change, and a fixture that no longer has the pages it was made for tests nothing.
func TestTheFixturesHoldWhatTheyAreFor(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		file   string
		column string
		want   [][2]int
		// lacks are pages the chunk must not have.
		lacks [][2]int
	}{
		{
			name:   "a dictionary that falls back to plain, over several pages",
			file:   "arrow_snappy.parquet",
			column: "name",
			want:   [][2]int{{pageDictionary, int(Plain)}, {pageData, int(RLEDictionary)}, {pageData, int(Plain)}},
			lacks:  [][2]int{{pageDataV2, int(Plain)}, {pageDataV2, int(RLEDictionary)}},
		},
		{
			name:   "booleans as runs in a page of the first version",
			file:   "arrow_plain.parquet",
			column: "flag",
			want:   [][2]int{{pageData, int(RLE)}},
		},
		{
			name:   "booleans a bit each",
			file:   "duckdb_snappy.parquet",
			column: "flag",
			want:   [][2]int{{pageData, int(Plain)}},
		},
		{
			name:   "the older name of the dictionary encoding",
			file:   "duckdb_snappy.parquet",
			column: "kind",
			want:   [][2]int{{pageDictionary, int(Plain)}, {pageData, int(PlainDictionary)}},
		},
		{
			name:   "pages of the second version by dictionary",
			file:   "arrow_pages_v2.parquet",
			column: "kind",
			want:   [][2]int{{pageDictionary, int(Plain)}, {pageDataV2, int(RLEDictionary)}},
			lacks:  [][2]int{{pageData, int(RLEDictionary)}},
		},
		{
			name:   "pages of the second version, plain",
			file:   "arrow_pages_v2_plain.parquet",
			column: "name",
			want:   [][2]int{{pageDataV2, int(Plain)}},
		},
		{
			name:   "booleans as runs in a page of the second version",
			file:   "arrow_pages_v2.parquet",
			column: "flag",
			want:   [][2]int{{pageDataV2, int(RLE)}},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			data := fixture(t, testCase.file)
			file := openFixture(t, testCase.file)

			index, found := file.Lookup(testCase.column)
			if !found {
				t.Fatalf("no column %s", testCase.column)
			}

			kinds := pageKinds(t, data, file.RowGroups[0].Chunks[index])
			for _, want := range testCase.want {
				if !slices.Contains(kinds, want) {
					t.Errorf("pages %v, want one of kind and encoding %v among them", kinds, want)
				}
			}
			for _, lacked := range testCase.lacks {
				if slices.Contains(kinds, lacked) {
					t.Errorf("pages %v, want none of kind and encoding %v", kinds, lacked)
				}
			}
		})
	}
}

func TestDecodeHybrid(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name  string
		data  []byte
		width int
		count int
		want  []uint32
		err   error
	}{
		{name: "a repeated value", data: []byte{0x0a, 0x03}, width: 2, count: 5, want: []uint32{3, 3, 3, 3, 3}},
		{name: "a repeated value of two bytes", data: []byte{0x04, 0x34, 0x02}, width: 10, count: 2, want: []uint32{0x234, 0x234}},
		// The specification's example: the numbers 0 to 7 in three bits each.
		{name: "packed values", data: []byte{0x03, 0x88, 0xc6, 0xfa}, width: 3, count: 8, want: []uint32{0, 1, 2, 3, 4, 5, 6, 7}},
		{name: "fewer than the packed run holds", data: []byte{0x03, 0x88, 0xc6, 0xfa}, width: 3, count: 5, want: []uint32{0, 1, 2, 3, 4}},
		{name: "a packed run cut at its padding", data: []byte{0x03, 0x88, 0x46}, width: 3, count: 5, want: []uint32{0, 1, 2, 3, 4}},
		{
			name:  "one kind of run after the other",
			data:  []byte{0x03, 0x88, 0xc6, 0xfa, 0x06, 0x05, 0x03, 0x88, 0xc6, 0xfa},
			width: 3,
			count: 13,
			want:  []uint32{0, 1, 2, 3, 4, 5, 6, 7, 5, 5, 5, 0, 1},
		},
		{name: "a run longer than what is asked for", data: []byte{0xc8, 0x01, 0x01}, width: 1, count: 3, want: []uint32{1, 1, 1}},
		{name: "a run of no values before one of some", data: []byte{0x00, 0x01, 0x04, 0x01}, width: 1, count: 2, want: []uint32{1, 1}},
		{name: "values of no bits", width: 0, count: 3, want: []uint32{0, 0, 0}},
		{name: "values of 32 bits", data: []byte{0x02, 0xff, 0xff, 0xff, 0xff}, width: 32, count: 1, want: []uint32{0xffffffff}},
		{name: "none asked for", data: []byte{0xff}, width: 3, count: 0},
		{name: "values of more than 32 bits", data: []byte{0x02, 0x00}, width: 33, count: 1, err: ErrMalformed},
		{name: "nothing where values belong", width: 3, count: 1, err: ErrMalformed},
		{name: "too few values", data: []byte{0x04, 0x01}, width: 1, count: 3, err: ErrMalformed},
		{name: "a repeated value cut short", data: []byte{0x04, 0x34}, width: 10, count: 2, err: ErrMalformed},
		{name: "a repeated value beyond its bits", data: []byte{0x04, 0x04}, width: 2, count: 2, err: ErrMalformed},
		{name: "packed values cut short", data: []byte{0x03, 0x88}, width: 3, count: 8, err: ErrMalformed},
		{name: "a header of more than 64 bits", data: slices.Concat([]byte{0x81}, bytes.Repeat([]byte{0x80}, 8), []byte{0x02, 0x07, 0x07}), width: 3, count: 1, err: ErrMalformed},
		{name: "a header that never ends", data: bytes.Repeat([]byte{0x80}, 12), width: 3, count: 1, err: ErrMalformed},
		{
			name:  "a packed run that says it is longer than anything",
			data:  []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f, 0x88, 0xc6, 0xfa, 0x00},
			width: 3,
			count: 9,
			want:  []uint32{0, 1, 2, 3, 4, 5, 6, 7, 0},
		},
		{
			name:  "nothing after a packed run that says it is longer than anything",
			data:  []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f, 0x88, 0xc6, 0xfa},
			width: 3,
			count: 9,
			err:   ErrMalformed,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeHybrid(nil, testCase.data, testCase.width, testCase.count)
			if !errors.Is(err, testCase.err) {
				t.Fatalf("error %v, want %v", err, testCase.err)
			}
			if !slices.Equal(got, testCase.want) {
				t.Errorf("values %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestPlainValues(t *testing.T) {
	t.Parallel()

	t.Run("booleans", func(t *testing.T) {
		t.Parallel()

		got, err := plainBooleans(nil, []byte{0b10100101, 0b00000001}, 9)
		if err != nil {
			t.Fatalf("plain booleans: %v", err)
		}
		if want := []bool{true, false, true, false, false, true, false, true, true}; !slices.Equal(got, want) {
			t.Errorf("values %v, want %v", got, want)
		}

		if _, err := plainBooleans(nil, []byte{0xff}, 9); !errors.Is(err, ErrMalformed) {
			t.Errorf("error %v for nine booleans in a byte", err)
		}
	})

	t.Run("byte arrays", func(t *testing.T) {
		t.Parallel()

		data := []byte{2, 0, 0, 0, 'h', 'i', 0, 0, 0, 0, 1, 0, 0, 0, '!'}

		got, err := plainByteArrays(nil, data, 3)
		if err != nil {
			t.Fatalf("plain byte arrays: %v", err)
		}
		if want := [][]byte{[]byte("hi"), {}, []byte("!")}; !reflect.DeepEqual(got, want) {
			t.Errorf("values %q, want %q", got, want)
		}

		// A value appended to must not run into the one after it.
		if grown := append(got[0], 'X'); data[6] != 0 || string(grown) != "hiX" {
			t.Errorf("a value grew into its page: %v", data)
		}

		testCases := []struct {
			name  string
			data  []byte
			count int
		}{
			{name: "more values than the page holds", data: data, count: 4},
			{name: "a value longer than the page", data: []byte{9, 0, 0, 0, 'h', 'i', 0, 0}, count: 1},
			{name: "a length of four gigabytes", data: []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}, count: 2},
		}

		for _, testCase := range testCases {
			if _, err := plainByteArrays(nil, testCase.data, testCase.count); !errors.Is(err, ErrMalformed) {
				t.Errorf("%s: error %v", testCase.name, err)
			}
		}
	})

	t.Run("values of one length", func(t *testing.T) {
		t.Parallel()

		decode := fixed(2, func(data []byte) []byte { return data })

		got, err := decode(nil, []byte{1, 2, 3, 4, 5}, 2)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if want := [][]byte{{1, 2}, {3, 4}}; !reflect.DeepEqual(got, want) {
			t.Errorf("values %v, want %v", got, want)
		}

		if _, err := decode(nil, []byte{1, 2, 3, 4, 5}, 3); !errors.Is(err, ErrMalformed) {
			t.Errorf("error %v for three values of two bytes in five", err)
		}
	})
}

func TestThriftSkipsWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()

	// A structure with a field of every kind, and then field 30 as the number 7.
	data := []byte{
		0x11,       // 1: true
		0x12,       // 2: false
		0x13, 0x7f, // 3: a byte
		0x14, 0x02, // 4: an i16
		0x15, 0x80, 0x01, // 5: an i32
		0x16, 0x04, // 6: an i64
		0x17, 1, 2, 3, 4, 5, 6, 7, 8, // 7: a double
		0x18, 0x02, 'h', 'i', // 8: a string
		0x19, 0x21, 0x00, 0x00, // 9: a list of two booleans, which as fields would end the structure
		0x19, 0xf5, 0x10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // 10: a list of sixteen i32
		0x1a, 0x18, 0x01, 'a', // 11: a set of one string
		0x1b, 0x01, 0x85, 0x01, 'k', 0x02, // 12: a map of a string to an i32
		0x1b, 0x00, // 13: a map of nothing
		0x1c, 0x15, 0x02, 0x1c, 0x00, 0x00, // 14: a structure with one in it
		0x08, 0x3a, 0x00, // 29, numbered in full: a string of none
		0x15, 0x0e, // 30: an i32
		0x00,
		0xaa, // what comes after the structure
	}

	reader := &thriftReader{data: data}
	var got int32

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		if id != 30 {
			return false, nil
		}
		value, err := reader.int32(kind)
		got = value
		return true, err
	})
	if err != nil {
		t.Fatalf("read struct: %v", err)
	}
	if got != 7 || reader.position != len(data)-1 {
		t.Errorf("field 30 is %d with %d of %d bytes read, want 7 and all but one", got, reader.position, len(data))
	}
}

func TestThriftRefuses(t *testing.T) {
	t.Parallel()

	// Structures within one another, each of them ended: all that is wrong with it is its depth.
	nested := append(bytes.Repeat([]byte{0x1c}, maxThriftDepth), make([]byte, maxThriftDepth+1)...)

	testCases := []struct {
		name string
		data []byte
	}{
		{name: "nothing", data: nil},
		{name: "a structure that does not end", data: []byte{0x15, 0x02}},
		{name: "a string longer than the data", data: []byte{0x18, 0x7f, 'a', 0x00}},
		{name: "a list longer than the data", data: []byte{0x19, 0xf5, 0xff, 0xff, 0x03, 0x00}},
		{name: "a map longer than the data", data: []byte{0x1b, 0xff, 0xff, 0x03, 0x55, 0x00}},
		{name: "a kind of value there is none of", data: []byte{0x1e, 0x00}},
		{name: "a field with no kind", data: []byte{0x10, 0x00}},
		{name: "structures nested too deep", data: nested},
		{name: "lists nested too deep", data: slices.Concat([]byte{0x19}, bytes.Repeat([]byte{0x19}, maxThriftDepth), []byte{0x05, 0x00})},
		{name: "maps nested too deep", data: slices.Concat([]byte{0x1b}, bytes.Repeat([]byte{0x01, 0x5b, 0x00}, maxThriftDepth), []byte{0x00, 0x00})},
		{name: "a number of more than 64 bits", data: slices.Concat([]byte{0x15}, bytes.Repeat([]byte{0x80}, 9), []byte{0x02, 0x00})},
		{name: "a field numbered past what a field can be", data: []byte{0x01, 0xfe, 0xff, 0x03, 0x11, 0x00}},
		{name: "a number that never ends", data: append([]byte{0x15}, bytes.Repeat([]byte{0xff}, 11)...)},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			reader := &thriftReader{data: testCase.data}
			if err := reader.readStruct(nil); !errors.Is(err, ErrMalformed) {
				t.Errorf("error %v, want malformed data", err)
			}
		})
	}
}

func TestAListOfMoreStructuresThanItsBytesAllow(t *testing.T) {
	t.Parallel()

	// Four structures with nothing in them.
	data := []byte{0x4c, 0x00, 0x00, 0x00, 0x00}

	testCases := []struct {
		name    string
		minimum int
		calls   int
		err     error
	}{
		{name: "structures that may be a byte", minimum: 1, calls: 4},
		{name: "structures that are three bytes at least", minimum: 3, err: ErrMalformed},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			reader := &thriftReader{data: data}
			calls := 0

			err := reader.structs(thriftList, testCase.minimum, func() error {
				calls++
				return reader.readStruct(nil)
			})
			if !errors.Is(err, testCase.err) || calls != testCase.calls {
				t.Errorf("error %v after %d structures, want %v after %d", err, calls, testCase.err, testCase.calls)
			}
		})
	}
}

func TestColumnsOf(t *testing.T) {
	t.Parallel()

	leaf := func(name string, repetition int) *schemaElement {
		return &schemaElement{name: name, hasType: true, physical: Int32, repetition: repetition}
	}
	group := func(name string, repetition int, children int) *schemaElement {
		return &schemaElement{name: name, repetition: repetition, children: children}
	}

	t.Run("levels follow the groups above a column", func(t *testing.T) {
		t.Parallel()

		columns, err := columnsOf([]*schemaElement{
			group("schema", repetitionRequired, 6),
			leaf("a", repetitionRequired),
			group("b", repetitionOptional, 2),
			leaf("c", repetitionOptional),
			group("d", repetitionRepeated, 1),
			leaf("e", repetitionRequired),
			leaf("f", repetitionOptional),
			// A column repeated on its own, a list of two levels as older writers have it, and one of three.
			leaf("g", repetitionRepeated),
			group("h", repetitionOptional, 1),
			leaf("array", repetitionRepeated),
			group("i", repetitionOptional, 1),
			group("list", repetitionRepeated, 1),
			leaf("element", repetitionOptional),
		})
		if err != nil {
			t.Fatalf("columns of: %v", err)
		}

		var got [][4]any
		for _, column := range columns {
			got = append(got, [4]any{column.Name, column.maxDefinition, column.maxRepetition, column.repeatedDefinition})
		}
		if want := [][4]any{{"a", 0, 0, 0}, {"b.c", 2, 0, 0}, {"b.d.e", 2, 1, 2}, {"f", 1, 0, 0}, {"g", 1, 1, 1}, {"h.array", 2, 1, 2}, {"i.list.element", 3, 1, 2}}; !reflect.DeepEqual(got, want) {
			t.Errorf("columns %v, want %v", got, want)
		}
	})

	deep := []*schemaElement{group("schema", repetitionRequired, 1)}
	for range maxSchemaDepth + 2 {
		deep = append(deep, group("g", repetitionOptional, 1))
	}
	deep = append(deep, leaf("x", repetitionRequired))

	testCases := []struct {
		name     string
		elements []*schemaElement
	}{
		{name: "no schema", elements: nil},
		{name: "a root that is a column", elements: []*schemaElement{leaf("a", repetitionRequired)}},
		{name: "more children than elements", elements: []*schemaElement{group("schema", repetitionRequired, 2), leaf("a", repetitionRequired)}},
		{name: "elements beyond the tree", elements: []*schemaElement{group("schema", repetitionRequired, 1), leaf("a", repetitionRequired), leaf("b", repetitionRequired)}},
		{name: "a column with children", elements: []*schemaElement{group("schema", repetitionRequired, 1), {name: "a", hasType: true, children: 1}, leaf("b", repetitionRequired)}},
		{name: "values of one length that is none", elements: []*schemaElement{group("schema", repetitionRequired, 1), {name: "a", hasType: true, physical: FixedLenByteArray}}},
		{name: "groups nested too deep", elements: deep},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if _, err := columnsOf(testCase.elements); !errors.Is(err, ErrMalformed) {
				t.Errorf("error %v, want malformed data", err)
			}
		})
	}
}

func TestNames(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		got  string
		want string
	}{
		{name: "a type", got: FixedLenByteArray.String(), want: "FIXED_LEN_BYTE_ARRAY"},
		{name: "a type there is none of", got: Type(99).String(), want: "99"},
		{name: "no converted type", got: ConvertedNone.String(), want: "NONE"},
		{name: "the last converted type", got: ConvertedInterval.String(), want: "INTERVAL"},
		{name: "a logical kind", got: LogicalTimestamp.String(), want: "TIMESTAMP"},
		{name: "a logical kind the format skips", got: LogicalKind(9).String(), want: "9"},
		{name: "a codec", got: Zstd.String(), want: "ZSTD"},
		{name: "an encoding", got: RLEDictionary.String(), want: "RLE_DICTIONARY"},
		{name: "an encoding the format skips", got: Encoding(1).String(), want: "1"},
		{name: "a negative number", got: Codec(-1).String(), want: "-1"},
	}

	for _, testCase := range testCases {
		if testCase.got != testCase.want {
			t.Errorf("%s: %q, want %q", testCase.name, testCase.got, testCase.want)
		}
	}
}
