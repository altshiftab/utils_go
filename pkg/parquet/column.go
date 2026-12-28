package parquet

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/bits"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/snappy"
)

// Values is one column of a row group. The slice of the column's type has an element for every row, and the others are nil. In Lists it has one for every element of the rows' lists, and what is said here of rows is said of those.
type Values struct {
	Type Type
	// Null marks the rows that have no value, whose element is zero. It is nil where every row has one.
	Null     []bool
	Booleans []bool
	Int32s   []int32
	Int64s   []int64
	Int96s   [][12]byte
	Floats   []float32
	Doubles  []float64
	// ByteArrays holds the values of a ByteArray and of a FixedLenByteArray column. They share the memory the pages were read into: one kept keeps its page.
	ByteArrays [][]byte
}

// Len is the number of rows.
func (v *Values) Len() int {
	if v == nil {
		return 0
	}
	return max(len(v.Booleans), len(v.Int32s), len(v.Int64s), len(v.Int96s), len(v.Floats), len(v.Doubles), len(v.ByteArrays))
}

// ReadColumn reads the values a column has in a row group, both by their index: the column's in File.Columns, which Lookup finds by name. A repeated column is read with ReadLists.
func (f *File) ReadColumn(rowGroup int, column int) (*Values, error) {
	group, described, chunk, err := f.chunk(rowGroup, column)
	if err != nil {
		return nil, err
	}

	if described.maxRepetition > 0 {
		return nil, fmt.Errorf("%w: column %q is repeated, and is read with ReadLists", ErrUnsupported, described.Name)
	}
	// A column that is not repeated has a value, or a null, for every row.
	if chunk.NumValues != group.NumRows {
		return nil, fmt.Errorf("%w: column %q has %d values in a row group of %d rows", ErrMalformed, described.Name, chunk.NumValues, group.NumRows)
	}

	reader := &chunkReader{column: described, chunk: chunk, total: int(group.NumRows), maxRows: f.MaxRowGroupRows, maxPageSize: f.MaxPageSize}
	values, err := f.read(reader)
	if err != nil {
		return nil, fmt.Errorf("row group %d, column %q: %w", rowGroup, described.Name, err)
	}

	return values, nil
}

// chunk finds a column's part of a row group, and refuses what is not read whatever the column holds.
func (f *File) chunk(rowGroup int, column int) (*RowGroup, *Column, *ColumnChunk, error) {
	if rowGroup < 0 || rowGroup >= len(f.RowGroups) {
		return nil, nil, nil, fmt.Errorf("%w: row group %d of %d", altshiftErrors.ErrValidationError, rowGroup, len(f.RowGroups))
	}
	if column < 0 || column >= len(f.Columns) {
		return nil, nil, nil, fmt.Errorf("%w: column %d of %d", altshiftErrors.ErrValidationError, column, len(f.Columns))
	}

	group := f.RowGroups[rowGroup]
	described := f.Columns[column]
	chunk := group.Chunks[column]

	if chunk.FilePath != "" {
		return nil, nil, nil, fmt.Errorf("%w: column %q is kept in another file, %q", ErrUnsupported, described.Name, chunk.FilePath)
	}
	if group.NumRows > f.MaxRowGroupRows || group.NumRows > math.MaxInt32 {
		return nil, nil, nil, fmt.Errorf("%w: a row group of %d rows, where %d are allowed", ErrUnsupported, group.NumRows, min(f.MaxRowGroupRows, math.MaxInt32))
	}

	return group, described, chunk, nil
}

// read fetches the bytes of the reader's chunk, and has it read them.
func (f *File) read(reader *chunkReader) (*Values, error) {
	if reader.total == 0 {
		// Nothing to read, and a writer may say nothing of where it is.
		return reader.read(nil)
	}

	offset, length := reader.chunk.Range()
	if offset < int64(len(magic)) || length < 0 || offset > f.size || length > f.size-offset {
		return nil, fmt.Errorf("%w: at %d for %d bytes in a file of %d", ErrMalformed, offset, length, f.size)
	}
	if length > math.MaxInt {
		return nil, fmt.Errorf("%w: a column of %d bytes, more than can be held at once here", ErrUnsupported, length)
	}

	data := make([]byte, length)
	if err := readAt(f.reader, data, offset); err != nil {
		return nil, err
	}

	return reader.read(data)
}

type chunkReader struct {
	column *Column
	chunk  *ColumnChunk
	// total is how many values the chunk has, with the nulls and, of a repeated column, the rows that have no elements.
	total int
	// maxRows is the most values a dictionary may have, and maxPageSize the most bytes a page may decompress to.
	maxRows     int64
	maxPageSize int64

	levels  []uint32
	indexes []uint32
	null    []bool
	anyNull bool

	// The rest is a repeated column's: where each row's elements start, how many there are so far, and the rows that have no list.
	repetitions []uint32
	offsets     []int
	elements    int
	nullLists   []bool
	anyNullList bool
}

func (c *chunkReader) read(data []byte) (*Values, error) {
	store, err := newStore(c.column)
	if err != nil {
		return nil, err
	}

	read := 0
	position := 0
	dictionary := false

	for read < c.total {
		if position >= len(data) {
			return nil, fmt.Errorf("%w: the pages end at %d of %d values", ErrMalformed, read, c.total)
		}

		header, size, err := decodePageHeader(data[position:])
		if err != nil {
			return nil, err
		}
		position += size

		if header.compressedSize > len(data)-position {
			return nil, fmt.Errorf("%w: a page of %d bytes with %d left", ErrMalformed, header.compressedSize, len(data)-position)
		}
		body := data[position : position+header.compressedSize]
		position += header.compressedSize

		if int64(header.uncompressedSize) > c.maxPageSize {
			return nil, fmt.Errorf("%w: a page of %d bytes, where %d are allowed", ErrUnsupported, header.uncompressedSize, c.maxPageSize)
		}

		switch header.kind {
		case pageDictionary:
			if dictionary || read != 0 {
				return nil, fmt.Errorf("%w: a dictionary that is not first or not alone", ErrMalformed)
			}
			if !header.described {
				return nil, fmt.Errorf("%w: a dictionary page that does not say what it holds", ErrMalformed)
			}
			if header.encoding != Plain && header.encoding != PlainDictionary {
				return nil, fmt.Errorf("%w: a dictionary encoded as %s", ErrUnsupported, header.encoding)
			}
			if c.column.Type == Boolean {
				return nil, fmt.Errorf("%w: a dictionary of booleans", ErrUnsupported)
			}
			// A dictionary a writer was handed may have values no row of this group uses, so it is held to what rows are: a value takes more here than the byte it may take of its page.
			if int64(header.values) > c.maxRows {
				return nil, fmt.Errorf("%w: a dictionary of %d values, where %d are allowed", ErrUnsupported, header.values, c.maxRows)
			}
			page, err := decompress(c.chunk.Codec, body, header.uncompressedSize)
			if err != nil {
				return nil, err
			}
			if err := store.setDictionary(page, header.values); err != nil {
				return nil, err
			}
			dictionary = true
		case pageData:
			if !header.described {
				return nil, fmt.Errorf("%w: a data page that does not say what it holds", ErrMalformed)
			}
			if header.values > c.total-read {
				return nil, fmt.Errorf("%w: a page of %d values where %d are left", ErrMalformed, header.values, c.total-read)
			}
			if header.values == 0 {
				// Nothing to take from it, so nothing is decompressed for it.
				continue
			}

			page, err := decompress(c.chunk.Codec, body, header.uncompressedSize)
			if err != nil {
				return nil, err
			}
			if err := c.dataPage(store, header, page); err != nil {
				return nil, err
			}
			read += header.values
		case pageDataV2:
			if !header.described {
				return nil, fmt.Errorf("%w: a data page that does not say what it holds", ErrMalformed)
			}
			if header.values > c.total-read {
				return nil, fmt.Errorf("%w: a page of %d values where %d are left", ErrMalformed, header.values, c.total-read)
			}

			if header.values == 0 {
				continue
			}

			// The levels come first and as they are: only the values after them are compressed. Each length is held to the page before the two are added, as the sum could wrap on 32 bits.
			repetition := header.repetitionLength
			if repetition > len(body) || header.definitionLength > len(body)-repetition || repetition+header.definitionLength > header.uncompressedSize ||
				(repetition != 0 && c.column.maxRepetition == 0) {
				return nil, fmt.Errorf("%w: levels of %d and %d bytes in a page of %d", ErrMalformed, header.repetitionLength, header.definitionLength, len(body))
			}
			levels := repetition + header.definitionLength
			codec := c.chunk.Codec
			if header.uncompressed {
				codec = Uncompressed
			}
			page, err := decompress(codec, body[levels:], header.uncompressedSize-levels)
			if err != nil {
				return nil, err
			}
			if err := c.values(store, header, body[:repetition], body[repetition:levels], page); err != nil {
				return nil, err
			}
			read += header.values
		default:
			// An index page, or a kind of page from after this was written: passed over, as the format asks.
		}
	}

	values := &Values{Type: c.column.Type}
	if c.anyNull {
		values.Null = c.null
	}
	store.finish(values)

	return values, nil
}

// dataPage reads a data page of the first version: the levels, repetition before definition and each with its length first, and then the values.
func (c *chunkReader) dataPage(store store, header *pageHeader, page []byte) error {
	var repetition, definition []byte
	var err error

	if c.column.maxRepetition > 0 {
		if repetition, page, err = cutLevels(page, header.repetitionEncoding, "repetition"); err != nil {
			return err
		}
	}
	if c.column.maxDefinition > 0 {
		if definition, page, err = cutLevels(page, header.definitionEncoding, "definition"); err != nil {
			return err
		}
	}

	return c.values(store, header, repetition, definition, page)
}

// cutLevels takes the levels a page starts with, and gives what follows them too.
func cutLevels(page []byte, encoding Encoding, kind string) ([]byte, []byte, error) {
	if encoding != RLE {
		return nil, nil, fmt.Errorf("%w: %s levels encoded as %s", ErrUnsupported, kind, encoding)
	}
	if len(page) < 4 {
		return nil, nil, fmt.Errorf("%w: a page without its %s levels", ErrMalformed, kind)
	}
	size := binary.LittleEndian.Uint32(page)
	if uint64(size) > uint64(len(page)-4) { //nolint:gosec // A length is not negative.
		return nil, nil, fmt.Errorf("%w: %s levels of %d bytes in a page of %d", ErrMalformed, kind, size, len(page))
	}
	return page[4 : 4+size], page[4+size:], nil
}

// values takes a page's values from its levels, which a column that is always there has none of, and what is written after them.
func (c *chunkReader) values(store store, header *pageHeader, repetition []byte, definition []byte, page []byte) error {
	present := header.values
	maxDefinition := uint32(c.column.maxDefinition) //nolint:gosec // A schema nests no deeper than maxSchemaDepth.

	c.levels = c.levels[:0]
	if maxDefinition > 0 {
		var err error
		if c.levels, err = decodeHybrid(c.levels, definition, bits.Len32(maxDefinition), header.values); err != nil {
			return err
		}
		if c.column.maxRepetition > 0 {
			if err := c.lists(repetition, header.values); err != nil {
				return err
			}
		}

		present = 0
		for _, level := range c.levels {
			if level > maxDefinition {
				return fmt.Errorf("%w: a definition level of %d where %d is the most", ErrMalformed, level, maxDefinition)
			}
			if level == maxDefinition {
				present++
			}
			c.null = append(c.null, level != maxDefinition)
		}
		if present != len(c.levels) {
			c.anyNull = true
		}
	}

	switch header.encoding {
	case Plain:
		if err := store.plain(page, present); err != nil {
			return err
		}
	case PlainDictionary, RLEDictionary:
		c.indexes = c.indexes[:0]
		if present > 0 {
			if len(page) < 1 {
				return fmt.Errorf("%w: a page without its indexes", ErrMalformed)
			}
			var err error
			if c.indexes, err = decodeHybrid(c.indexes, page[1:], int(page[0]), present); err != nil {
				return err
			}
		}
		if err := store.indexed(c.indexes); err != nil {
			return err
		}
	case RLE:
		// Booleans as runs, which a writer may choose over a bit each. Their length comes first, as with levels.
		if c.column.Type != Boolean {
			return fmt.Errorf("%w: values of type %s encoded as %s", ErrUnsupported, c.column.Type, header.encoding)
		}
		c.indexes = c.indexes[:0]
		// A page of nulls alone has no values, and a writer may write nothing for them, not even their length.
		if present > 0 {
			if len(page) < 4 {
				return fmt.Errorf("%w: a page without its values", ErrMalformed)
			}
			size := binary.LittleEndian.Uint32(page)
			if uint64(size) > uint64(len(page)-4) { //nolint:gosec // A length is not negative.
				return fmt.Errorf("%w: values of %d bytes in a page of %d", ErrMalformed, size, len(page))
			}
			var err error
			if c.indexes, err = decodeHybrid(c.indexes, page[4:4+size], 1, present); err != nil {
				return err
			}
		}
		if err := store.numbered(c.indexes); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: values encoded as %s", ErrUnsupported, header.encoding)
	}

	if maxDefinition == 0 {
		store.spread(nil, 0)
	} else {
		store.spread(c.levels, maxDefinition)
	}

	return nil
}

func decompress(codec Codec, body []byte, size int) ([]byte, error) {
	if size == 0 && len(body) == 0 {
		// A page of nulls alone has no values to compress, and a writer may write nothing for them.
		return nil, nil
	}

	switch codec {
	case Uncompressed:
		if len(body) != size {
			return nil, fmt.Errorf("%w: an uncompressed page of %d bytes that says %d", ErrMalformed, len(body), size)
		}
		return body, nil
	case Snappy:
		length, err := snappy.DecodedLength(body)
		if err != nil {
			return nil, fmt.Errorf("%w: snappy decoded length: %w", ErrMalformed, err)
		}
		if length != size {
			return nil, fmt.Errorf("%w: a page that decodes to %d bytes and says %d", ErrMalformed, length, size)
		}
		page, err := snappy.Decode(nil, body)
		if err != nil {
			return nil, fmt.Errorf("%w: snappy decode: %w", ErrMalformed, err)
		}
		return page, nil
	case Gzip:
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("%w: gzip new reader: %w", ErrMalformed, err)
		}
		// One byte more than was promised is read, to tell a page that is longer.
		page, err := io.ReadAll(io.LimitReader(reader, int64(size)+1))
		if err != nil {
			return nil, fmt.Errorf("%w: gzip read: %w", ErrMalformed, err)
		}
		if len(page) != size {
			return nil, fmt.Errorf("%w: a page that decodes to another length than the %d bytes it says", ErrMalformed, size)
		}
		return page, nil
	default:
		return nil, fmt.Errorf("%w: pages compressed with %s", ErrUnsupported, codec)
	}
}

// store gathers a column's values of one type, a page at a time: the page's values as they are written, without the nulls, and then one for each row.
type store interface {
	setDictionary(data []byte, count int) error
	plain(data []byte, count int) error
	indexed(indexes []uint32) error
	// numbered takes values that were written as numbers of a few bits.
	numbered(numbers []uint32) error
	spread(levels []uint32, maxDefinition uint32)
	finish(values *Values)
}

type typedStore[T any] struct {
	decode     func(destination []T, data []byte, count int) ([]T, error)
	assign     func(values *Values, rows []T)
	number     func(number uint32) T
	dictionary []T
	dense      []T
	rows       []T
}

func (s *typedStore[T]) setDictionary(data []byte, count int) error {
	dictionary, err := s.decode(nil, data, count)
	s.dictionary = dictionary
	return err
}

func (s *typedStore[T]) plain(data []byte, count int) error {
	dense, err := s.decode(s.dense[:0], data, count)
	s.dense = dense
	return err
}

func (s *typedStore[T]) indexed(indexes []uint32) error {
	s.dense = s.dense[:0]
	for _, index := range indexes {
		if uint64(index) >= uint64(len(s.dictionary)) {
			return fmt.Errorf("%w: index %d into a dictionary of %d", ErrMalformed, index, len(s.dictionary))
		}
		s.dense = append(s.dense, s.dictionary[index])
	}
	return nil
}

func (s *typedStore[T]) numbered(numbers []uint32) error {
	if s.number == nil {
		return fmt.Errorf("%w: values written as numbers of a few bits", ErrUnsupported)
	}
	s.dense = s.dense[:0]
	for _, number := range numbers {
		s.dense = append(s.dense, s.number(number))
	}
	return nil
}

func (s *typedStore[T]) spread(levels []uint32, maxDefinition uint32) {
	if levels == nil {
		s.rows = append(s.rows, s.dense...)
		return
	}

	next := 0
	for _, level := range levels {
		var value T
		if level == maxDefinition && next < len(s.dense) {
			value = s.dense[next]
			next++
		}
		s.rows = append(s.rows, value)
	}
}

func (s *typedStore[T]) finish(values *Values) {
	if s.rows == nil {
		// A column of no rows is still a column of its type.
		s.rows = []T{}
	}
	s.assign(values, s.rows)
}

func newStore(column *Column) (store, error) {
	switch column.Type {
	case Boolean:
		return &typedStore[bool]{
			decode: plainBooleans,
			assign: func(values *Values, rows []bool) { values.Booleans = rows },
			number: func(number uint32) bool { return number != 0 },
		}, nil
	case Int32:
		return &typedStore[int32]{
			decode: fixed(4, func(data []byte) int32 { return int32(binary.LittleEndian.Uint32(data)) }), //nolint:gosec // The bits of a signed number, as they are stored.
			assign: func(values *Values, rows []int32) { values.Int32s = rows },
		}, nil
	case Int64:
		return &typedStore[int64]{
			decode: fixed(8, func(data []byte) int64 { return int64(binary.LittleEndian.Uint64(data)) }), //nolint:gosec // The bits of a signed number, as they are stored.
			assign: func(values *Values, rows []int64) { values.Int64s = rows },
		}, nil
	case Int96:
		return &typedStore[[12]byte]{
			decode: fixed(12, func(data []byte) [12]byte { return [12]byte(data) }),
			assign: func(values *Values, rows [][12]byte) { values.Int96s = rows },
		}, nil
	case Float:
		return &typedStore[float32]{
			decode: fixed(4, func(data []byte) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(data)) }),
			assign: func(values *Values, rows []float32) { values.Floats = rows },
		}, nil
	case Double:
		return &typedStore[float64]{
			decode: fixed(8, func(data []byte) float64 { return math.Float64frombits(binary.LittleEndian.Uint64(data)) }),
			assign: func(values *Values, rows []float64) { values.Doubles = rows },
		}, nil
	case ByteArray:
		return &typedStore[[]byte]{decode: plainByteArrays, assign: func(values *Values, rows [][]byte) { values.ByteArrays = rows }}, nil
	case FixedLenByteArray:
		return &typedStore[[]byte]{
			decode: fixed(column.TypeLength, func(data []byte) []byte { return data }),
			assign: func(values *Values, rows [][]byte) { values.ByteArrays = rows },
		}, nil
	default:
		return nil, fmt.Errorf("%w: a column of type %s", ErrUnsupported, column.Type)
	}
}

// fixed reads values that each take the same number of bytes.
func fixed[T any](width int, value func(data []byte) T) func(destination []T, data []byte, count int) ([]T, error) {
	return func(destination []T, data []byte, count int) ([]T, error) {
		if width <= 0 || count < 0 || count > len(data)/width {
			return nil, fmt.Errorf("%w: %d values of %d bytes in %d", ErrMalformed, count, width, len(data))
		}
		for index := range count {
			destination = append(destination, value(data[index*width:(index+1)*width:(index+1)*width]))
		}
		return destination, nil
	}
}

// plainBooleans reads booleans, a bit each and the low bit of a byte first.
func plainBooleans(destination []bool, data []byte, count int) ([]bool, error) {
	if count < 0 || (int64(count)+7)/8 > int64(len(data)) {
		return nil, fmt.Errorf("%w: %d booleans in %d bytes", ErrMalformed, count, len(data))
	}
	for index := range count {
		destination = append(destination, data[index/8]>>(index%8)&1 == 1)
	}
	return destination, nil
}

// plainByteArrays reads values that each say their length first.
func plainByteArrays(destination [][]byte, data []byte, count int) ([][]byte, error) {
	if count < 0 || count > len(data)/4 {
		return nil, fmt.Errorf("%w: %d byte arrays in %d bytes", ErrMalformed, count, len(data))
	}
	position := 0
	for range count {
		if len(data)-position < 4 {
			return nil, fmt.Errorf("%w: a byte array without its length", ErrMalformed)
		}
		length := binary.LittleEndian.Uint32(data[position:])
		position += 4
		if uint64(length) > uint64(len(data)-position) { //nolint:gosec // A length is not negative.
			return nil, fmt.Errorf("%w: a byte array of %d bytes with %d left", ErrMalformed, length, len(data)-position)
		}
		end := position + int(length)
		destination = append(destination, data[position:end:end])
		position = end
	}
	return destination, nil
}
