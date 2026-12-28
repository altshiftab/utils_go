//nolint:gosec // The numbers converted are the rows of the fixtures, a few thousand.
package parquet

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

const fixtureListsSmall = 30

// expectedList is what the repeated column of a name holds in a row, nil where it holds no list. It follows testdata/generate.py.
func expectedList(name string, row int) []any {
	list := func(count int, element func(index int) any) []any {
		elements := make([]any, 0, count)
		for index := range count {
			elements = append(elements, element(index))
		}
		return elements
	}
	words := func() []any {
		if row%5 == 0 {
			return nil
		}
		return list(row%4, func(index int) any {
			if (row+index)%4 == 0 {
				return nil
			}
			return fmt.Appendf(nil, "w%d-%d", row, index)
		})
	}

	switch {
	case strings.HasPrefix(name, "words."):
		return words()
	case strings.HasPrefix(name, "outer.words."):
		if row%4 == 0 {
			return nil
		}
		return words()
	case strings.HasPrefix(name, "numbers."):
		return list(row%3, func(index int) any { return int32(row + index) })
	case strings.HasPrefix(name, "entries."):
		if row%7 == 0 {
			return nil
		}
		return list(row%5, func(index int) any {
			switch {
			case (row+index)%6 == 0:
				return nil
			case strings.HasSuffix(name, ".key"):
				return fmt.Appendf(nil, "k%d", index)
			case (row+index)%3 == 0:
				return nil
			}
			return int64(row + index)
		})
	case strings.HasPrefix(name, "pairs."):
		if row%6 == 0 {
			return nil
		}
		return list(row%3, func(index int) any {
			switch {
			case strings.HasSuffix(name, ".key"):
				return fmt.Appendf(nil, "p%d", index)
			case (row+index)%4 == 0:
				return nil
			}
			return int32(index)
		})
	case strings.HasPrefix(name, "none."):
		return nil
	}

	return []any{"no such column in the fixtures: " + name}
}

func listAt(lists *Lists, row int) []any {
	if lists.Null != nil && lists.Null[row] {
		return nil
	}

	elements := make([]any, 0, lists.Offsets[row+1]-lists.Offsets[row])
	for index := lists.Offsets[row]; index < lists.Offsets[row+1]; index++ {
		elements = append(elements, valueAt(lists.Values, index))
	}

	return elements
}

func TestReadLists(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		rows int
	}{
		{name: "arrow_lists.parquet", rows: fixtureRows},
		{name: "arrow_lists_plain.parquet", rows: fixtureRows},
		{name: "arrow_lists_pages_v2.parquet", rows: fixtureRows},
		{name: "arrow_lists_small.parquet", rows: fixtureListsSmall},
		{name: "arrow_lists_empty.parquet", rows: 0},
		{name: "duckdb_lists.parquet", rows: fixtureRows},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			file := openFixture(t, testCase.name)
			read := 0

			for index, column := range file.Columns {
				if !column.Repeated || strings.HasPrefix(column.Name, "grid.") {
					continue
				}
				read++

				row := 0
				for group := range file.RowGroups {
					lists, err := file.ReadLists(group, index)
					if err != nil {
						t.Fatalf("column %s, row group %d: %v", column.Name, group, err)
					}
					if int64(lists.Len()) != file.RowGroups[group].NumRows {
						t.Fatalf("column %s, row group %d: %d lists for %d rows", column.Name, group, lists.Len(), file.RowGroups[group].NumRows)
					}

					for position := range lists.Len() {
						if got, want := listAt(lists, position), expectedList(column.Name, row); !reflect.DeepEqual(got, want) {
							t.Fatalf("column %s, row %d: %v, want %v", column.Name, row, got, want)
						}
						row++
					}
				}

				if row != testCase.rows {
					t.Errorf("column %s: %d rows, want %d", column.Name, row, testCase.rows)
				}
			}

			// The words, the numbers, two of the entries, two of the pairs, the words in a group and the lists that are never there.
			if read != 8 {
				t.Errorf("%d columns of lists, want 8", read)
			}
		})
	}
}

// TestTheListFixturesHaveSeveralPages keeps honest the fixtures whose rows are to be gathered from more than one page.
func TestTheListFixturesHaveSeveralPages(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		file string
		kind int
	}{
		{file: "arrow_lists.parquet", kind: pageData},
		{file: "arrow_lists_pages_v2.parquet", kind: pageDataV2},
	}

	for _, testCase := range testCases {
		t.Run(testCase.file, func(t *testing.T) {
			t.Parallel()

			file := openFixture(t, testCase.file)
			index := slices.IndexFunc(file.Columns, func(column *Column) bool { return strings.HasPrefix(column.Name, "words.") })
			if index < 0 {
				t.Fatal("no column of words")
			}

			pages := 0
			for _, kind := range pageKinds(t, fixture(t, testCase.file), file.RowGroups[0].Chunks[index]) {
				if kind[0] == testCase.kind {
					pages++
				}
			}
			if pages < 2 {
				t.Errorf("%d data pages of kind %d, want several", pages, testCase.kind)
			}
		})
	}
}

func TestReadListsRefuses(t *testing.T) {
	t.Parallel()

	words := "words.list.element"

	testCases := []struct {
		name   string
		column string
		group  int
		change func(file *File, chunk *ColumnChunk)
		want   error
	}{
		{name: "a row group past the last", column: words, group: 1, want: altshiftErrors.ErrValidationError},
		{name: "a column that is not repeated", column: "id", want: altshiftErrors.ErrValidationError},
		{name: "lists within lists", column: "grid.list.element.list.element", want: ErrUnsupported},
		{name: "a column in another file", column: words, change: func(_ *File, chunk *ColumnChunk) { chunk.FilePath = "other.parquet" }, want: ErrUnsupported},
		{name: "more rows than are allowed", column: words, change: func(file *File, _ *ColumnChunk) { file.MaxRowGroupRows = fixtureListsSmall - 1 }, want: ErrUnsupported},
		{name: "more values than are allowed", column: words, change: func(file *File, chunk *ColumnChunk) { file.MaxRowGroupRows = chunk.NumValues - 1 }, want: ErrUnsupported},
		{name: "fewer values than rows", column: words, change: func(_ *File, chunk *ColumnChunk) { chunk.NumValues = fixtureListsSmall - 1 }, want: ErrMalformed},
		{name: "values and no rows", column: words, change: func(file *File, _ *ColumnChunk) { file.RowGroups[0].NumRows = 0 }, want: ErrMalformed},
		{name: "lists for more rows than there are", column: words, change: func(file *File, _ *ColumnChunk) { file.RowGroups[0].NumRows-- }, want: ErrMalformed},
		{name: "lists for fewer rows than there are", column: words, change: func(file *File, _ *ColumnChunk) { file.RowGroups[0].NumRows++ }, want: ErrMalformed},
		{name: "more values than the pages have", column: words, change: func(_ *File, chunk *ColumnChunk) { chunk.NumValues++ }, want: ErrMalformed},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			file := openFixture(t, "arrow_lists_small.parquet")
			index, found := file.Lookup(testCase.column)
			if !found {
				t.Fatalf("no column %s", testCase.column)
			}
			if testCase.change != nil {
				testCase.change(file, file.RowGroups[0].Chunks[index])
			}

			if _, err := file.ReadLists(testCase.group, index); !errors.Is(err, testCase.want) {
				t.Errorf("error %v, want %v", err, testCase.want)
			}
		})
	}
}

// listPage is a data page of the first version whose levels are packed, eight at most: a bit each for the repetition, two for the definition.
func listPage(repetition byte, definition uint16, count int, values []byte) []byte {
	body := slices.Concat(
		[]byte{2, 0, 0, 0, 0x03, repetition},
		[]byte{3, 0, 0, 0, 0x03, byte(definition), byte(definition >> 8)},
		values,
	)
	return dataPage(count, Plain, len(body), body)
}

func TestListsMadeByHand(t *testing.T) {
	t.Parallel()

	// An optional list of optional bytes: level 0 is no list, 1 an empty one, 2 a null in one and 3 a value.
	column := &Column{Name: "letters", Type: FixedLenByteArray, TypeLength: 1, Optional: true, Repeated: true, maxDefinition: 3, maxRepetition: 1, repeatedDefinition: 2}

	testCases := []struct {
		name     string
		total    int
		pages    [][]byte
		offsets  []int
		elements int
		null     []bool
		values   *Values
		err      error
	}{
		{
			name:     "every kind of nothing",
			total:    5,
			pages:    [][]byte{listPage(0b10000, 0b11_10_01_00_11, 5, []byte("ab"))},
			offsets:  []int{0, 1, 1, 1},
			elements: 3,
			null:     []bool{false, true, false, false},
			values:   &Values{Type: FixedLenByteArray, Null: []bool{false, true, false}, ByteArrays: [][]byte{[]byte("a"), nil, []byte("b")}},
		},
		{
			name:     "a row that goes on in the next page",
			total:    3,
			pages:    [][]byte{listPage(0b00, 0b11_11, 2, []byte("ab")), listPage(0b1, 0b11, 1, []byte("c"))},
			offsets:  []int{0, 1},
			elements: 3,
			null:     []bool{false, false},
			values:   &Values{Type: FixedLenByteArray, ByteArrays: [][]byte{[]byte("a"), []byte("b"), []byte("c")}},
		},
		{name: "a first value that goes on with a row", total: 1, pages: [][]byte{listPage(0b1, 0b11, 1, []byte("a"))}, err: ErrMalformed},
		{name: "a row that goes on with nothing", total: 2, pages: [][]byte{listPage(0b10, 0b01_11, 2, []byte("a"))}, err: ErrMalformed},
		{name: "an empty list that goes on", total: 2, pages: [][]byte{listPage(0b10, 0b11_01, 2, []byte("a"))}, err: ErrMalformed},
		{name: "no list that goes on", total: 2, pages: [][]byte{listPage(0b10, 0b11_00, 2, []byte("a"))}, err: ErrMalformed},
		{name: "an empty list that goes on in the next page", total: 2, pages: [][]byte{listPage(0b0, 0b01, 1, nil), listPage(0b1, 0b11, 1, []byte("a"))}, err: ErrMalformed},
		{name: "fewer values than the levels say", total: 2, pages: [][]byte{listPage(0b10, 0b11_11, 2, []byte("a"))}, err: ErrMalformed},
		{
			name:  "repetition levels packed the old way",
			total: 1,
			pages: [][]byte{page(pageData, 1, 5, thriftNumbers(1, int(Plain), int(RLE), int(BitPacked)), []byte("a"))},
			err:   ErrUnsupported,
		},
		{name: "repetition levels longer than their page", total: 1, pages: [][]byte{dataPage(1, Plain, 5, []byte{9, 0, 0, 0, 0x03})}, err: ErrMalformed},
		{name: "a page that ends after its repetition levels", total: 1, pages: [][]byte{dataPage(1, Plain, 6, []byte{2, 0, 0, 0, 0x03, 0x00})}, err: ErrMalformed},
		{
			name:     "a page of the second version",
			total:    3,
			pages:    [][]byte{listPageV2(3, 2, 3, []byte{0x03, 0b010, 0x03, 0b01_11_11, 0x00, 'a', 'b'})},
			offsets:  []int{0, 2},
			elements: 2,
			null:     []bool{false, false},
			values:   &Values{Type: FixedLenByteArray, ByteArrays: [][]byte{[]byte("a"), []byte("b")}},
		},
		{name: "a page of the second version shorter than its repetition levels", total: 3, pages: [][]byte{listPageV2(3, 8, 0, []byte{0x03, 0b010, 0x03, 0b01_11_11, 0x00, 'a', 'b'})}, err: ErrMalformed},
		{name: "a page of the second version shorter than both its levels", total: 3, pages: [][]byte{listPageV2(3, 4, 4, []byte{0x03, 0b010, 0x03, 0b01_11_11, 0x00, 'a', 'b'})}, err: ErrMalformed},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			reader := &chunkReader{column: column, chunk: &ColumnChunk{}, total: testCase.total, maxRows: 8, maxPageSize: DefaultMaxPageSize}

			values, err := reader.read(slices.Concat(testCase.pages...))
			if !errors.Is(err, testCase.err) {
				t.Fatalf("error %v, want %v", err, testCase.err)
			}
			if testCase.err != nil {
				return
			}
			if !slices.Equal(reader.offsets, testCase.offsets) || reader.elements != testCase.elements || !slices.Equal(reader.nullLists, testCase.null) {
				t.Errorf("offsets %v of %d elements, null %v, want %v of %d, %v", reader.offsets, reader.elements, reader.nullLists, testCase.offsets, testCase.elements, testCase.null)
			}
			if !sameValues(values, testCase.values) {
				t.Errorf("values %+v, want %+v", values, testCase.values)
			}
		})
	}
}

func listPageV2(count int, repetitionLength int, definitionLength int, body []byte) []byte {
	return page(pageDataV2, len(body), 8, thriftNumbers(count, 0, count, int(Plain), definitionLength, repetitionLength), body)
}
