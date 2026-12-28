// Package parquet reads Apache Parquet files: the metadata of any file, and the values of its columns, those of lists and maps included.
//
// It reads what the common writers produce by default and says so where a file goes beyond that, with an error that is ErrUnsupported and names what was met:
//
//   - Data pages of both versions, their values plain or by dictionary, with the dictionary falling back to plain within a column where the writer did so, and booleans as runs. The delta encodings and the split byte streams are not read.
//   - Pages uncompressed, or compressed with Snappy or gzip.
//   - Every physical type. A value is given as it is stored, and the column's converted and logical types say how the writer meant it read: a timestamp is an int64, a decimal the bytes or the number that holds it.
//   - Columns that are required or optional, at any depth of optional groups. A value under a group that is absent is null.
//   - Repeated columns, as a list or a map has, with ReadLists: each row's elements, with no list, an empty one and one of nulls told apart. Lists within lists are described by the metadata and not read.
//
// A file is not trusted. One that is damaged, or made to do harm, is refused with an error that is ErrMalformed; what a file may make the reader hold is bounded by File.MaxRowGroupRows and File.MaxPageSize, and by the metadata, of which some dozens of times its size is held. Files of parquet-mr before 1.3, which miscount the size of a column that has a dictionary, are refused as cut short.
//
// It does not write, does not check the checksums of pages, and reads neither encrypted files nor the page indexes and bloom filters, which it passes over.
//
// A file is read through an io.ReaderAt, a column of a row group at a time and that column's bytes only, so a file larger than memory can be walked, and one reached by ranges of its bytes is asked for no more than is read. ColumnChunk.Range tells which bytes those are.
package parquet

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
)

// Both are a file's fault and not the reader's, and say so in the terms the rest of the module goes by: a service handed a file answers them as it does any input it cannot take.
var (
	ErrMalformed   = fmt.Errorf("malformed data: %w", altshiftErrors.ErrParseError)
	ErrUnsupported = fmt.Errorf("unsupported: %w", altshiftErrors.ErrValidationError)
)

const (
	magic          = "PAR1"
	magicEncrypted = "PARE"
)

// DefaultMaxRowGroupRows is how many rows of a row group File reads unless told otherwise.
//
// A few bytes of a file can stand for any number of equal values, so the number is bounded by what is allowed rather than by what the file holds.
const DefaultMaxRowGroupRows = 1 << 24

// DefaultMaxPageSize is how many bytes a page may decompress to unless File is told otherwise. Writers aim at a megabyte or so; gzip can make a thousand times its input.
const DefaultMaxPageSize = 1 << 28

// Type is how a column's values are stored.
type Type int

const (
	Boolean Type = iota
	Int32
	Int64
	Int96
	Float
	Double
	ByteArray
	FixedLenByteArray
)

func (t Type) String() string {
	return name(int(t), "BOOLEAN", "INT32", "INT64", "INT96", "FLOAT", "DOUBLE", "BYTE_ARRAY", "FIXED_LEN_BYTE_ARRAY")
}

// ConvertedType is the older of the two ways a writer says what a column's values mean. Zero is none.
type ConvertedType int

const (
	ConvertedNone ConvertedType = iota
	ConvertedUTF8
	ConvertedMap
	ConvertedMapKeyValue
	ConvertedList
	ConvertedEnum
	ConvertedDecimal
	ConvertedDate
	ConvertedTimeMillis
	ConvertedTimeMicros
	ConvertedTimestampMillis
	ConvertedTimestampMicros
	ConvertedUint8
	ConvertedUint16
	ConvertedUint32
	ConvertedUint64
	ConvertedInt8
	ConvertedInt16
	ConvertedInt32
	ConvertedInt64
	ConvertedJSON
	ConvertedBSON
	ConvertedInterval
)

func (t ConvertedType) String() string {
	return name(
		int(t),
		"NONE", "UTF8", "MAP", "MAP_KEY_VALUE", "LIST", "ENUM", "DECIMAL", "DATE", "TIME_MILLIS", "TIME_MICROS", "TIMESTAMP_MILLIS", "TIMESTAMP_MICROS",
		"UINT_8", "UINT_16", "UINT_32", "UINT_64", "INT_8", "INT_16", "INT_32", "INT_64", "JSON", "BSON", "INTERVAL",
	)
}

// LogicalKind is which logical type a column has. The values are the format's own numbers.
type LogicalKind int

const (
	LogicalString    LogicalKind = 1
	LogicalMap       LogicalKind = 2
	LogicalList      LogicalKind = 3
	LogicalEnum      LogicalKind = 4
	LogicalDecimal   LogicalKind = 5
	LogicalDate      LogicalKind = 6
	LogicalTime      LogicalKind = 7
	LogicalTimestamp LogicalKind = 8
	LogicalInteger   LogicalKind = 10
	LogicalUnknown   LogicalKind = 11
	LogicalJSON      LogicalKind = 12
	LogicalBSON      LogicalKind = 13
	LogicalUUID      LogicalKind = 14
	LogicalFloat16   LogicalKind = 15
)

func (k LogicalKind) String() string {
	return name(
		int(k),
		"", "STRING", "MAP", "LIST", "ENUM", "DECIMAL", "DATE", "TIME", "TIMESTAMP", "", "INTEGER", "UNKNOWN", "JSON", "BSON", "UUID", "FLOAT16",
	)
}

// TimeUnit is what a time or a timestamp counts in. Zero is none.
type TimeUnit int

const (
	Millis TimeUnit = 1
	Micros TimeUnit = 2
	Nanos  TimeUnit = 3
)

// LogicalType is the newer of the two ways a writer says what a column's values mean.
type LogicalType struct {
	Kind LogicalKind
	// Unit and AdjustedToUTC are those of a time or a timestamp.
	Unit          TimeUnit
	AdjustedToUTC bool
	// BitWidth and Signed are those of an integer.
	BitWidth int
	Signed   bool
	// Scale and Precision are those of a decimal.
	Scale     int
	Precision int
}

// Codec is what a column's pages are compressed with.
type Codec int

const (
	Uncompressed Codec = iota
	Snappy
	Gzip
	LZO
	Brotli
	LZ4
	Zstd
	LZ4Raw
)

func (c Codec) String() string {
	return name(int(c), "UNCOMPRESSED", "SNAPPY", "GZIP", "LZO", "BROTLI", "LZ4", "ZSTD", "LZ4_RAW")
}

// Encoding is how a page's values or levels are written.
type Encoding int

const (
	Plain                Encoding = 0
	PlainDictionary      Encoding = 2
	RLE                  Encoding = 3
	BitPacked            Encoding = 4
	DeltaBinaryPacked    Encoding = 5
	DeltaLengthByteArray Encoding = 6
	DeltaByteArray       Encoding = 7
	RLEDictionary        Encoding = 8
	ByteStreamSplit      Encoding = 9
)

func (e Encoding) String() string {
	return name(
		int(e),
		"PLAIN", "", "PLAIN_DICTIONARY", "RLE", "BIT_PACKED", "DELTA_BINARY_PACKED", "DELTA_LENGTH_BYTE_ARRAY", "DELTA_BYTE_ARRAY", "RLE_DICTIONARY", "BYTE_STREAM_SPLIT",
	)
}

func name(value int, names ...string) string {
	if value >= 0 && value < len(names) && names[value] != "" {
		return names[value]
	}
	return strconv.Itoa(value)
}

// Column is one column of values: a leaf of the schema.
type Column struct {
	// Name is the column's path joined by dots, which for a column of the top level is its name.
	Name string
	Path []string
	Type Type
	// TypeLength is the length of every value of a FixedLenByteArray column.
	TypeLength int
	// Optional says a row may have no value: the column, or a group above it, is optional.
	Optional bool
	// Repeated says a row may have several values, which ReadLists reads and ReadColumn does not.
	Repeated      bool
	ConvertedType ConvertedType
	// Logical is nil where the writer gave none.
	Logical *LogicalType
	// Scale and Precision are those of a decimal told by its converted type.
	Scale     int
	Precision int

	maxDefinition int
	maxRepetition int
	// repeatedDefinition is the definition level from which a repeated column has an element, null or not.
	repeatedDefinition int
}

// ColumnChunk is one column's part of a row group.
type ColumnChunk struct {
	Type      Type
	Path      []string
	Codec     Codec
	Encodings []Encoding
	// NumValues counts the nulls too.
	NumValues        int64
	CompressedSize   int64
	UncompressedSize int64
	DataPageOffset   int64
	// DictionaryPageOffset is zero where the writer told of none.
	DictionaryPageOffset int64
	// FilePath is set where the chunk is kept in another file, which is not followed.
	FilePath string
}

// Range tells where in the file the chunk's pages are: all that reading the column of this row group takes.
func (c *ColumnChunk) Range() (int64, int64) {
	offset := c.DataPageOffset
	// A chunk of no rows may have a dictionary and no data page.
	if c.DictionaryPageOffset > 0 && (c.DictionaryPageOffset < offset || offset <= 0) {
		offset = c.DictionaryPageOffset
	}
	return offset, c.CompressedSize
}

// RowGroup is a run of the file's rows, each of its columns stored apart.
type RowGroup struct {
	NumRows       int64
	TotalByteSize int64
	// Chunks has one chunk per column, in the order of File.Columns.
	Chunks []*ColumnChunk
}

// File is an open Parquet file: its metadata, and the reader its columns are read from.
type File struct {
	Version   int
	NumRows   int64
	CreatedBy string
	// KeyValues is what the writer attached to the file: an Arrow schema, pandas' description of its index, and the like.
	KeyValues map[string]string
	Columns   []*Column
	RowGroups []*RowGroup
	// MaxRowGroupRows refuses a row group of more rows, and a repeated column or a dictionary of more values. Open sets it to DefaultMaxRowGroupRows.
	MaxRowGroupRows int64
	// MaxPageSize refuses a page that decompresses to more bytes. Open sets it to DefaultMaxPageSize.
	MaxPageSize int64

	reader io.ReaderAt
	size   int64
}

// Lookup finds a column by its name: its path joined by dots. Where a name with a dot in it makes two columns share one, the first is found, and Column.Path tells them apart.
func (f *File) Lookup(name string) (int, bool) {
	for index, column := range f.Columns {
		if column != nil && column.Name == name {
			return index, true
		}
	}
	return 0, false
}

// Open reads the metadata of a file of the given size.
func Open(reader io.ReaderAt, size int64) (*File, error) {
	if reader == nil {
		return nil, nil_error.New("reader")
	}

	const trailer = 8
	if size < int64(len(magic)+trailer) {
		return nil, fmt.Errorf("%w: %d bytes are no parquet file", ErrMalformed, size)
	}

	head := make([]byte, len(magic))
	if err := readAt(reader, head, 0); err != nil {
		return nil, err
	}
	tail := make([]byte, trailer)
	if err := readAt(reader, tail, size-trailer); err != nil {
		return nil, err
	}

	if string(head) == magicEncrypted || string(tail[4:]) == magicEncrypted {
		return nil, fmt.Errorf("%w: an encrypted file", ErrUnsupported)
	}
	if string(head) != magic || string(tail[4:]) != magic {
		return nil, fmt.Errorf("%w: no parquet file: it starts with %q and ends with %q", ErrMalformed, head, tail[4:])
	}

	length := int64(uint32(tail[0]) | uint32(tail[1])<<8 | uint32(tail[2])<<16 | uint32(tail[3])<<24)
	if length > size-int64(len(magic)+trailer) {
		return nil, fmt.Errorf("%w: metadata of %d bytes in a file of %d", ErrMalformed, length, size)
	}

	if length > math.MaxInt {
		return nil, fmt.Errorf("%w: metadata of %d bytes, more than can be held at once here", ErrUnsupported, length)
	}

	footer := make([]byte, length)
	if err := readAt(reader, footer, size-trailer-length); err != nil {
		return nil, err
	}

	file, err := decodeFile(footer)
	if err != nil {
		return nil, err
	}
	file.reader = reader
	file.size = size
	file.MaxRowGroupRows = DefaultMaxRowGroupRows
	file.MaxPageSize = DefaultMaxPageSize

	return file, nil
}

func readAt(reader io.ReaderAt, buffer []byte, offset int64) error {
	read, err := reader.ReadAt(buffer, offset)
	if read == len(buffer) {
		return nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return altshiftErrors.NewWithTrace(fmt.Errorf("read at: %w", err), offset, len(buffer), read)
}

func joinPath(path []string) string {
	return strings.Join(path, ".")
}
