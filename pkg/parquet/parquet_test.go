//nolint:gosec // The numbers converted are the rows of the fixtures, a few thousand.
package parquet

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

// The fixtures are written by testdata/generate.py, and what a row holds follows from its number there as here.

const (
	fixtureRows  = 2000
	fixtureSmall = 60
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}

	return data
}

func openFixture(t *testing.T, name string) *File {
	t.Helper()

	data := fixture(t, name)
	file, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}

	return file
}

// expected is what the column of a name holds in a row, nil where it holds nothing.
func expected(column *Column, row int) any {
	switch column.Name {
	case "id":
		return int64(row)
	case "flag":
		if row%7 == 0 {
			return nil
		}
		return row%3 == 0
	case "small":
		if row%11 == 0 {
			return nil
		}
		return int32(row%100 - 50)
	case "big":
		return int64(row) * 1_000_003
	case "ratio":
		return float32(row) / 4
	case "value":
		if row%5 == 0 {
			return nil
		}
		return float64(row) * 0.5
	case "name":
		return fmt.Appendf(nil, "row-%d", row)
	case "kind":
		if row%13 == 0 {
			return nil
		}
		return fmt.Appendf(nil, "kind-%d", row%5)
	case "text":
		if row%2 == 0 {
			return []byte{}
		}
		return []byte(strings.Repeat("x", row%40))
	case "data":
		return []byte{byte(row % 256), byte(row / 256 % 256)}
	case "fixed":
		if row%9 == 0 {
			return nil
		}
		return binary.BigEndian.AppendUint32(nil, uint32(row))
	case "stamp":
		if column.Type == Int96 {
			// Nanoseconds of the day, then the Julian day: 1970-01-01 is 2440588.
			var value [12]byte
			binary.LittleEndian.PutUint64(value[:8], uint64(row)*1_000_000_000)
			binary.LittleEndian.PutUint32(value[8:], 2440588)
			return value
		}
		return int64(row) * 1_000_000
	case "day":
		return int32(row)
	case "amount":
		// A decimal of nine digits is an INT32 to one writer and four bytes to the other.
		if column.Type == Int32 {
			return int32(row)
		}
		return binary.BigEndian.AppendUint32(nil, uint32(row))
	case "nothing":
		return nil
	case "point.x":
		if row%4 == 0 {
			return nil
		}
		return int32(row)
	case "point.label":
		if row%4 == 0 || row%3 == 0 {
			return nil
		}
		return fmt.Appendf(nil, "p%d", row)
	}

	return fmt.Sprintf("no such column in the fixtures: %s", column.Name)
}

func valueAt(values *Values, row int) any {
	if values.Null != nil && values.Null[row] {
		return nil
	}

	switch values.Type {
	case Boolean:
		return values.Booleans[row]
	case Int32:
		return values.Int32s[row]
	case Int64:
		return values.Int64s[row]
	case Int96:
		return values.Int96s[row]
	case Float:
		return values.Floats[row]
	case Double:
		return values.Doubles[row]
	default:
		// An empty value is one all the same.
		return append([]byte{}, values.ByteArrays[row]...)
	}
}

func TestReadColumn(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		rows      int
		rowGroups int
		columns   int
		// unread are the columns ReadColumn refuses.
		unread map[string]error
	}{
		{name: "arrow_snappy.parquet", rows: fixtureRows, rowGroups: 3, columns: 15},
		{name: "arrow_plain.parquet", rows: fixtureRows, rowGroups: 3, columns: 15},
		{name: "arrow_gzip.parquet", rows: fixtureRows, rowGroups: 3, columns: 15},
		{name: "arrow_pages_v2.parquet", rows: fixtureRows, rowGroups: 3, columns: 15},
		{name: "arrow_pages_v2_plain.parquet", rows: fixtureRows, rowGroups: 3, columns: 15},
		{name: "arrow_int96.parquet", rows: fixtureRows, rowGroups: 3, columns: 2},
		{name: "arrow_small.parquet", rows: fixtureSmall, rowGroups: 1, columns: 15},
		{name: "arrow_empty.parquet", rows: 0, rowGroups: 1, columns: 15},
		{name: "arrow_nested.parquet", rows: fixtureRows, rowGroups: 3, columns: 4, unread: map[string]error{"tags.list.element": ErrUnsupported}},
		{name: "arrow_delta.parquet", rows: fixtureSmall, rowGroups: 1, columns: 15, unread: map[string]error{"big": ErrUnsupported}},
		{name: "duckdb_snappy.parquet", rows: fixtureRows, rowGroups: 1, columns: 14},
		{name: "duckdb_plain.parquet", rows: fixtureRows, rowGroups: 1, columns: 14},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			file := openFixture(t, testCase.name)

			if file.NumRows != int64(testCase.rows) || len(file.RowGroups) != testCase.rowGroups || len(file.Columns) != testCase.columns {
				t.Fatalf(
					"%d rows in %d row groups of %d columns, want %d in %d of %d",
					file.NumRows, len(file.RowGroups), len(file.Columns), testCase.rows, testCase.rowGroups, testCase.columns,
				)
			}

			for index, column := range file.Columns {
				row := 0

				for group := range file.RowGroups {
					values, err := file.ReadColumn(group, index)

					if want := testCase.unread[column.Name]; want != nil {
						if !errors.Is(err, want) {
							t.Errorf("column %s: error %v, want %v", column.Name, err, want)
						}
						continue
					}
					if err != nil {
						t.Fatalf("column %s, row group %d: %v", column.Name, group, err)
					}

					if int64(values.Len()) != file.RowGroups[group].NumRows {
						t.Fatalf("column %s, row group %d: %d values for %d rows", column.Name, group, values.Len(), file.RowGroups[group].NumRows)
					}
					if values.Null != nil && !column.Optional {
						t.Errorf("column %s is required and has nulls", column.Name)
					}

					for position := range values.Len() {
						if got, want := valueAt(values, position), expected(column, row); !reflect.DeepEqual(got, want) {
							t.Fatalf("column %s, row %d: %v (%T), want %v (%T)", column.Name, row, got, got, want, want)
						}
						row++
					}
				}

				if testCase.unread[column.Name] == nil && row != testCase.rows {
					t.Errorf("column %s: %d rows, want %d", column.Name, row, testCase.rows)
				}
			}
		})
	}
}

func TestWhatIsNotReadSaysSo(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		file    string
		message string
	}{
		{name: "a codec", file: "arrow_zstd.parquet", message: "ZSTD"},
		{name: "an encoding", file: "arrow_delta.parquet", message: "DELTA_BINARY_PACKED"},
		{name: "a repeated column", file: "arrow_nested.parquet", message: "repeated"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			file := openFixture(t, testCase.file)

			var refused error
			for index := range file.Columns {
				if _, err := file.ReadColumn(0, index); err != nil {
					refused = err
					if !errors.Is(err, ErrUnsupported) {
						t.Fatalf("column %d: %v, want what is unsupported", index, err)
					}
				}
			}

			if refused == nil || !strings.Contains(refused.Error(), testCase.message) {
				t.Errorf("error %v, want one that names %q", refused, testCase.message)
			}
		})
	}
}

func TestMetadata(t *testing.T) {
	t.Parallel()

	file := openFixture(t, "arrow_snappy.parquet")

	if !strings.HasPrefix(file.CreatedBy, "parquet-cpp-arrow") {
		t.Errorf("created by %q", file.CreatedBy)
	}
	if file.KeyValues["ARROW:schema"] == "" {
		t.Errorf("key values %v, want the writer's schema among them", file.KeyValues)
	}
	if _, found := file.Lookup("no such column"); found {
		t.Error("a column that is not there was found")
	}

	testCases := []struct {
		name     string
		column   string
		physical Type
		optional bool
		check    func(column *Column) bool
	}{
		{name: "a required number", column: "id", physical: Int64, check: func(column *Column) bool {
			return column.Logical == nil && column.ConvertedType == ConvertedNone
		}},
		{name: "a required string", column: "name", physical: ByteArray, check: func(column *Column) bool {
			return column.ConvertedType == ConvertedUTF8 && column.Logical != nil && column.Logical.Kind == LogicalString
		}},
		{name: "bytes", column: "data", physical: ByteArray, optional: true, check: func(column *Column) bool {
			return column.ConvertedType == ConvertedNone && column.Logical == nil
		}},
		{name: "bytes of one length", column: "fixed", physical: FixedLenByteArray, optional: true, check: func(column *Column) bool {
			return column.TypeLength == 4
		}},
		{name: "a timestamp", column: "stamp", physical: Int64, optional: true, check: func(column *Column) bool {
			return column.ConvertedType == ConvertedTimestampMicros && column.Logical != nil && column.Logical.Kind == LogicalTimestamp &&
				column.Logical.Unit == Micros && column.Logical.AdjustedToUTC
		}},
		{name: "a date", column: "day", physical: Int32, optional: true, check: func(column *Column) bool {
			return column.ConvertedType == ConvertedDate && column.Logical != nil && column.Logical.Kind == LogicalDate
		}},
		{name: "a decimal", column: "amount", physical: FixedLenByteArray, optional: true, check: func(column *Column) bool {
			return column.ConvertedType == ConvertedDecimal && column.Scale == 2 && column.Precision == 9 && column.Logical != nil &&
				column.Logical.Kind == LogicalDecimal && column.Logical.Scale == 2 && column.Logical.Precision == 9
		}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			index, found := file.Lookup(testCase.column)
			if !found {
				t.Fatalf("no column %s", testCase.column)
			}

			column := file.Columns[index]
			if column.Type != testCase.physical || column.Optional != testCase.optional || column.Repeated || !testCase.check(column) {
				t.Errorf("column %+v, logical %+v", column, column.Logical)
			}

			chunk := file.RowGroups[0].Chunks[index]
			if chunk.Codec != Snappy || chunk.NumValues != file.RowGroups[0].NumRows || len(chunk.Encodings) == 0 {
				t.Errorf("chunk %+v", chunk)
			}
		})
	}

	t.Run("a column under a group", func(t *testing.T) {
		t.Parallel()

		nested := openFixture(t, "arrow_nested.parquet")

		index, found := nested.Lookup("point.label")
		if !found {
			t.Fatal("no column point.label")
		}
		if column := nested.Columns[index]; !reflect.DeepEqual(column.Path, []string{"point", "label"}) || !column.Optional || column.Repeated {
			t.Errorf("column %+v", column)
		}

		index, found = nested.Lookup("tags.list.element")
		if !found {
			t.Fatal("no column tags.list.element")
		}
		if column := nested.Columns[index]; !column.Repeated {
			t.Errorf("column %+v, want it repeated", column)
		}
	})
}

// recordingReader notes what is read of a file.
type recordingReader struct {
	reader io.ReaderAt
	reads  [][2]int64
}

func (r *recordingReader) ReadAt(buffer []byte, offset int64) (int, error) {
	r.reads = append(r.reads, [2]int64{offset, int64(len(buffer))})
	return r.reader.ReadAt(buffer, offset)
}

func TestAColumnIsReadByItsRangeAlone(t *testing.T) {
	t.Parallel()

	data := fixture(t, "arrow_snappy.parquet")
	reader := &recordingReader{reader: bytes.NewReader(data)}

	file, err := Open(reader, int64(len(data)))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	index, _ := file.Lookup("kind")
	reader.reads = nil

	if _, err := file.ReadColumn(1, index); err != nil {
		t.Fatalf("read column: %v", err)
	}

	offset, length := file.RowGroups[1].Chunks[index].Range()
	if want := [][2]int64{{offset, length}}; !reflect.DeepEqual(reader.reads, want) {
		t.Errorf("reads %v, want %v", reader.reads, want)
	}
	if length <= 0 || length >= int64(len(data))/10 {
		t.Errorf("a column's range of %d bytes in a file of %d", length, len(data))
	}
}

func TestOpenRefuses(t *testing.T) {
	t.Parallel()

	whole := fixture(t, "arrow_small.parquet")

	replaced := func(offset int, with string) []byte {
		data := bytes.Clone(whole)
		if offset < 0 {
			offset += len(data)
		}
		copy(data[offset:], with)
		return data
	}

	testCases := []struct {
		name string
		data []byte
		want error
	}{
		{name: "nothing", data: nil, want: ErrMalformed},
		{name: "less than a file", data: []byte("PAR1PAR1"), want: ErrMalformed},
		{name: "another kind of file", data: []byte("%PDF-1.7 and so on, for a while"), want: ErrMalformed},
		{name: "a file cut short", data: whole[:len(whole)-100], want: ErrMalformed},
		{name: "an encrypted file", data: replaced(-4, "PARE"), want: ErrUnsupported},
		{name: "metadata longer than the file", data: replaced(-8, "\xff\xff\xff\x7f"), want: ErrMalformed},
		{name: "metadata of no length", data: replaced(-8, "\x00\x00\x00\x00"), want: ErrMalformed},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if _, err := Open(bytes.NewReader(testCase.data), int64(len(testCase.data))); !errors.Is(err, testCase.want) {
				t.Errorf("error %v, want %v", err, testCase.want)
			}
		})
	}

	t.Run("no reader", func(t *testing.T) {
		t.Parallel()

		if _, err := Open(nil, 100); err == nil {
			t.Error("no error")
		}
	})

	t.Run("a file shorter than it is said to be", func(t *testing.T) {
		t.Parallel()

		if _, err := Open(bytes.NewReader(whole[:len(whole)/2]), int64(len(whole))); err == nil || errors.Is(err, ErrMalformed) {
			t.Errorf("error %v, want the reader's own", err)
		}
	})
}

func TestReadColumnRefuses(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		group  int
		column int
		change func(file *File)
		want   error
	}{
		{name: "a row group before the first", group: -1, want: altshiftErrors.ErrValidationError},
		{name: "a row group past the last", group: 1, want: altshiftErrors.ErrValidationError},
		{name: "a column before the first", column: -1, want: altshiftErrors.ErrValidationError},
		{name: "a column past the last", column: 15, want: altshiftErrors.ErrValidationError},
		{name: "more rows than are allowed", change: func(file *File) { file.MaxRowGroupRows = fixtureSmall - 1 }, want: ErrUnsupported},
		{name: "a column in another file", change: func(file *File) { file.RowGroups[0].Chunks[0].FilePath = "other.parquet" }, want: ErrUnsupported},
		{name: "a column past the file's end", change: func(file *File) { file.RowGroups[0].Chunks[0].CompressedSize = 1 << 40 }, want: ErrMalformed},
		{name: "a column before the file's start", change: func(file *File) {
			file.RowGroups[0].Chunks[0].DataPageOffset = 0
			file.RowGroups[0].Chunks[0].DictionaryPageOffset = 0
		}, want: ErrMalformed},
		{name: "a column that starts in the middle of a page", change: func(file *File) { file.RowGroups[0].Chunks[0].DictionaryPageOffset += 3 }, want: ErrMalformed},
		{name: "a column of other values than rows", change: func(file *File) { file.RowGroups[0].Chunks[0].NumValues-- }, want: ErrMalformed},
		{name: "a column cut short", change: func(file *File) { file.RowGroups[0].Chunks[0].CompressedSize -= 10 }, want: ErrMalformed},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			file := openFixture(t, "arrow_small.parquet")
			if testCase.change != nil {
				testCase.change(file)
			}

			if _, err := file.ReadColumn(testCase.group, testCase.column); !errors.Is(err, testCase.want) {
				t.Errorf("error %v, want %v", err, testCase.want)
			}
		})
	}
}

// readWhole reads a column that may be damaged, repeated or not: it must be refused, or have something for every row and hang together.
func readWhole(t *testing.T, file *File, group int, column int, what string) {
	t.Helper()

	rows := file.RowGroups[group].NumRows

	if file.Columns[column].Repeated {
		lists, err := file.ReadLists(group, column)
		if err != nil {
			return
		}
		if int64(lists.Len()) != rows || (lists.Null != nil && len(lists.Null) != lists.Len()) {
			t.Fatalf("%s: %d lists and %d nulls for %d rows", what, lists.Len(), len(lists.Null), rows)
		}
		if lists.Offsets[0] != 0 || lists.Offsets[lists.Len()] != lists.Values.Len() || !slices.IsSorted(lists.Offsets) {
			t.Fatalf("%s: offsets %v into %d values", what, lists.Offsets, lists.Values.Len())
		}
		if lists.Values.Null != nil && len(lists.Values.Null) != lists.Values.Len() {
			t.Fatalf("%s: %d values and %d nulls", what, lists.Values.Len(), len(lists.Values.Null))
		}
		return
	}

	values, err := file.ReadColumn(group, column)
	if err != nil {
		return
	}
	if int64(values.Len()) != rows || (values.Null != nil && len(values.Null) != values.Len()) {
		t.Fatalf("%s: %d values and %d nulls for %d rows", what, values.Len(), len(values.Null), rows)
	}
}

// TestADamagedFileIsRefusedOrRead changes every byte of a file in turn, and of its metadata to several values: whatever comes of it, reading must end, and with an error or with as many values as rows.
func TestADamagedFileIsRefusedOrRead(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"arrow_small.parquet", "arrow_lists_small.parquet"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			damage(t, fixture(t, name))
		})
	}
}

func damage(t *testing.T, whole []byte) {
	t.Helper()

	footer := int(binary.LittleEndian.Uint32(whole[len(whole)-8:]))

	read := func(t *testing.T, data []byte, what string) {
		t.Helper()

		file, err := Open(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return
		}
		// What a few damaged bytes may claim is not what this test is about.
		file.MaxRowGroupRows = 1 << 16

		for group := range file.RowGroups {
			for column := range file.Columns {
				readWhole(t, file, group, column, what)
			}
		}
	}

	for position := range whole {
		changes := []byte{whole[position] ^ 0xff}
		if position >= len(whole)-8-footer {
			changes = append(changes, whole[position]^0x01, whole[position]^0x80, whole[position]+1, 0, 0x7f)
		}

		for _, change := range changes {
			data := bytes.Clone(whole)
			data[position] = change
			read(t, data, fmt.Sprintf("byte %d as %#x", position, change))
		}
	}

	for length := range whole {
		read(t, whole[:length], fmt.Sprintf("the first %d bytes", length))
	}
}
