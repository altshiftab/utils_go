package parquet

import (
	"fmt"
)

// The numbers of fields are those of parquet.thrift.

const (
	repetitionRequired = 0
	repetitionOptional = 1
	repetitionRepeated = 2
)

// The fewest bytes a structure of the metadata is written in: its required fields, each a byte of header and a byte of value at least, and the byte that ends it.
const (
	// A name.
	minSchemaElement = 3
	// The columns, the size and the number of rows.
	minRowGroup = 7
	// The offset in the file and the description, which has a type, a codec, a number of values, two sizes and an offset.
	minColumnChunk = 16
	// A key.
	minKeyValue = 3
)

// maxSchemaDepth bounds how deep the groups of a schema nest.
const maxSchemaDepth = 64

type schemaElement struct {
	name          string
	hasType       bool
	physical      Type
	typeLength    int
	repetition    int
	children      int
	convertedType ConvertedType
	scale         int
	precision     int
	logical       *LogicalType
}

func decodeFile(footer []byte) (*File, error) {
	reader := &thriftReader{data: footer}
	file := &File{}

	var elements []*schemaElement

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		switch id {
		case 1:
			version, err := reader.int32(kind)
			file.Version = int(version)
			return true, err
		case 2:
			return true, reader.structs(kind, minSchemaElement, func() error {
				element, err := decodeSchemaElement(reader)
				elements = append(elements, element)
				return err
			})
		case 3:
			rows, err := reader.integer(kind)
			file.NumRows = rows
			return true, err
		case 4:
			return true, reader.structs(kind, minRowGroup, func() error {
				group, err := decodeRowGroup(reader)
				file.RowGroups = append(file.RowGroups, group)
				return err
			})
		case 5:
			return true, reader.structs(kind, minKeyValue, func() error {
				key, value, err := decodeKeyValue(reader)
				if err != nil {
					return err
				}
				if file.KeyValues == nil {
					file.KeyValues = make(map[string]string)
				}
				file.KeyValues[key] = value
				return nil
			})
		case 6:
			createdBy, err := reader.text(kind)
			file.CreatedBy = createdBy
			return true, err
		case 8:
			// A file may be encrypted and its metadata left to read.
			return false, fmt.Errorf("%w: an encrypted file", ErrUnsupported)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}

	if file.Columns, err = columnsOf(elements); err != nil {
		return nil, err
	}

	if file.NumRows < 0 {
		return nil, fmt.Errorf("%w: %d rows", ErrMalformed, file.NumRows)
	}

	var rows int64
	for index, group := range file.RowGroups {
		if group.NumRows < 0 || group.NumRows > file.NumRows-rows {
			return nil, fmt.Errorf("%w: row group %d has %d rows of the file's %d", ErrMalformed, index, group.NumRows, file.NumRows)
		}
		rows += group.NumRows

		if len(group.Chunks) != len(file.Columns) {
			return nil, fmt.Errorf("%w: row group %d has %d columns where the schema has %d", ErrMalformed, index, len(group.Chunks), len(file.Columns))
		}
		for position, chunk := range group.Chunks {
			if column := file.Columns[position]; chunk.Type != column.Type {
				return nil, fmt.Errorf("%w: row group %d stores column %q as %s where the schema says %s", ErrMalformed, index, column.Name, chunk.Type, column.Type)
			}
		}
	}
	if rows != file.NumRows {
		return nil, fmt.Errorf("%w: the row groups have %d rows where the file says %d", ErrMalformed, rows, file.NumRows)
	}

	return file, nil
}

func decodeSchemaElement(reader *thriftReader) (*schemaElement, error) {
	element := &schemaElement{}

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		switch id {
		case 1:
			physical, err := reader.int32(kind)
			if err != nil {
				return true, err
			}
			if physical < int32(Boolean) || physical > int32(FixedLenByteArray) {
				return true, fmt.Errorf("%w: a column of type %d", ErrUnsupported, physical)
			}
			element.physical = Type(physical)
			element.hasType = true
			return true, nil
		case 2:
			length, err := reader.int32(kind)
			element.typeLength = int(length)
			return true, err
		case 3:
			repetition, err := reader.int32(kind)
			if err == nil && (repetition < repetitionRequired || repetition > repetitionRepeated) {
				err = fmt.Errorf("%w: a repetition of %d", ErrMalformed, repetition)
			}
			element.repetition = int(repetition)
			return true, err
		case 4:
			text, err := reader.text(kind)
			element.name = text
			return true, err
		case 5:
			children, err := reader.int32(kind)
			if err == nil && children < 0 {
				err = fmt.Errorf("%w: a group of %d children", ErrMalformed, children)
			}
			element.children = int(children)
			return true, err
		case 6:
			converted, err := reader.int32(kind)
			if err == nil && converted >= 0 && converted < int32(ConvertedInterval) {
				element.convertedType = ConvertedType(converted + 1)
			}
			return true, err
		case 7:
			scale, err := reader.int32(kind)
			element.scale = int(scale)
			return true, err
		case 8:
			precision, err := reader.int32(kind)
			element.precision = int(precision)
			return true, err
		case 10:
			logical, err := decodeLogicalType(reader, kind)
			element.logical = logical
			return true, err
		}
		return false, nil
	})

	return element, err
}

// decodeLogicalType reads the union: the one member that is set says the kind, and its fields the rest.
func decodeLogicalType(reader *thriftReader, kind byte) (*LogicalType, error) {
	if kind != thriftStruct {
		return nil, fmt.Errorf("%w: a logical type of kind %d", ErrMalformed, kind)
	}

	var logical *LogicalType

	err := reader.readStruct(func(member int16, kind byte) (bool, error) {
		if kind != thriftStruct {
			return false, nil
		}

		current := &LogicalType{Kind: LogicalKind(member)}
		logical = current

		return true, reader.readStruct(func(id int16, kind byte) (bool, error) {
			switch current.Kind { //nolint:exhaustive // The other kinds have nothing more to them.
			case LogicalDecimal:
				switch id {
				case 1:
					scale, err := reader.int32(kind)
					current.Scale = int(scale)
					return true, err
				case 2:
					precision, err := reader.int32(kind)
					current.Precision = int(precision)
					return true, err
				}
			case LogicalTime, LogicalTimestamp:
				switch id {
				case 1:
					adjusted, err := reader.boolean(kind)
					current.AdjustedToUTC = adjusted
					return true, err
				case 2:
					if kind != thriftStruct {
						return false, nil
					}
					// The unit is a union too, of structures with nothing in them.
					return true, reader.readStruct(func(unit int16, _ byte) (bool, error) {
						if unit >= int16(Millis) && unit <= int16(Nanos) {
							current.Unit = TimeUnit(unit)
						}
						return false, nil
					})
				}
			case LogicalInteger:
				switch id {
				case 1:
					width, err := reader.integer(kind)
					current.BitWidth = int(width)
					return true, err
				case 2:
					signed, err := reader.boolean(kind)
					current.Signed = signed
					return true, err
				}
			}
			return false, nil
		})
	})

	return logical, err
}

// columnsOf turns the schema, written as a tree's elements depth first, into its leaves.
func columnsOf(elements []*schemaElement) ([]*Column, error) {
	if len(elements) == 0 {
		return nil, fmt.Errorf("%w: no schema", ErrMalformed)
	}

	var columns []*Column
	position := 1

	var walk func(children int, path []string, definition int, repetition int, repeated int, depth int) error
	walk = func(children int, path []string, definition int, repetition int, repeated int, depth int) error {
		if depth > maxSchemaDepth {
			return fmt.Errorf("%w: a schema nested more than %d deep", ErrMalformed, maxSchemaDepth)
		}

		for range children {
			if position >= len(elements) {
				return fmt.Errorf("%w: the schema names more children than it has", ErrMalformed)
			}
			element := elements[position]
			position++

			elementPath := append(path[:len(path):len(path)], element.name)
			elementDefinition := definition
			elementRepetition := repetition
			elementRepeated := repeated
			switch element.repetition {
			case repetitionOptional:
				elementDefinition++
			case repetitionRepeated:
				elementDefinition++
				elementRepetition++
				elementRepeated = elementDefinition
			}

			if !element.hasType {
				if err := walk(element.children, elementPath, elementDefinition, elementRepetition, elementRepeated, depth+1); err != nil {
					return err
				}
				continue
			}

			if element.children != 0 {
				return fmt.Errorf("%w: column %q has children", ErrMalformed, joinPath(elementPath))
			}
			if element.physical == FixedLenByteArray && element.typeLength <= 0 {
				return fmt.Errorf("%w: column %q has values of %d bytes", ErrMalformed, joinPath(elementPath), element.typeLength)
			}

			columns = append(columns, &Column{
				Name:               joinPath(elementPath),
				Path:               elementPath,
				Type:               element.physical,
				TypeLength:         element.typeLength,
				Optional:           elementDefinition > 0,
				Repeated:           elementRepetition > 0,
				ConvertedType:      element.convertedType,
				Logical:            element.logical,
				Scale:              element.scale,
				Precision:          element.precision,
				maxDefinition:      elementDefinition,
				maxRepetition:      elementRepetition,
				repeatedDefinition: elementRepeated,
			})
		}

		return nil
	}

	root := elements[0]
	if root.hasType {
		return nil, fmt.Errorf("%w: the schema's root is a column", ErrMalformed)
	}
	if err := walk(root.children, nil, 0, 0, 0, 0); err != nil {
		return nil, err
	}
	if position != len(elements) {
		return nil, fmt.Errorf("%w: the schema has %d elements beyond its tree", ErrMalformed, len(elements)-position)
	}

	return columns, nil
}

func decodeKeyValue(reader *thriftReader) (string, string, error) {
	var key, value string

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		var err error
		switch id {
		case 1:
			key, err = reader.text(kind)
			return true, err
		case 2:
			value, err = reader.text(kind)
			return true, err
		}
		return false, nil
	})

	return key, value, err
}

func decodeRowGroup(reader *thriftReader) (*RowGroup, error) {
	group := &RowGroup{}

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		switch id {
		case 1:
			return true, reader.structs(kind, minColumnChunk, func() error {
				chunk, err := decodeColumnChunk(reader)
				group.Chunks = append(group.Chunks, chunk)
				return err
			})
		case 2:
			size, err := reader.integer(kind)
			group.TotalByteSize = size
			return true, err
		case 3:
			rows, err := reader.integer(kind)
			group.NumRows = rows
			return true, err
		}
		return false, nil
	})

	return group, err
}

func decodeColumnChunk(reader *thriftReader) (*ColumnChunk, error) {
	chunk := &ColumnChunk{}
	described := false

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		switch id {
		case 1:
			path, err := reader.text(kind)
			chunk.FilePath = path
			return true, err
		case 3:
			if kind != thriftStruct {
				return false, nil
			}
			described = true
			return true, decodeColumnMetadata(reader, chunk)
		case 8:
			return false, fmt.Errorf("%w: an encrypted column", ErrUnsupported)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if !described {
		// An encrypted column keeps its description elsewhere.
		return nil, fmt.Errorf("%w: a column with no description of its own, as an encrypted one has", ErrUnsupported)
	}

	return chunk, nil
}

func decodeColumnMetadata(reader *thriftReader, chunk *ColumnChunk) error {
	return reader.readStruct(func(id int16, kind byte) (bool, error) {
		switch id {
		case 1:
			physical, err := reader.int32(kind)
			if err == nil && (physical < int32(Boolean) || physical > int32(FixedLenByteArray)) {
				err = fmt.Errorf("%w: a column of type %d", ErrUnsupported, physical)
			}
			chunk.Type = Type(physical)
			return true, err
		case 2:
			inner, count, err := reader.list(kind)
			if err != nil {
				return true, err
			}
			for range count {
				encoding, err := reader.int32(inner)
				if err != nil {
					return true, err
				}
				chunk.Encodings = append(chunk.Encodings, Encoding(encoding))
			}
			return true, nil
		case 3:
			inner, count, err := reader.list(kind)
			if err != nil {
				return true, err
			}
			for range count {
				part, err := reader.text(inner)
				if err != nil {
					return true, err
				}
				chunk.Path = append(chunk.Path, part)
			}
			return true, nil
		case 4:
			codec, err := reader.int32(kind)
			chunk.Codec = Codec(codec)
			return true, err
		case 5:
			values, err := reader.integer(kind)
			chunk.NumValues = values
			return true, err
		case 6:
			size, err := reader.integer(kind)
			chunk.UncompressedSize = size
			return true, err
		case 7:
			size, err := reader.integer(kind)
			chunk.CompressedSize = size
			return true, err
		case 9:
			offset, err := reader.integer(kind)
			chunk.DataPageOffset = offset
			return true, err
		case 11:
			offset, err := reader.integer(kind)
			chunk.DictionaryPageOffset = offset
			return true, err
		}
		return false, nil
	})
}

const (
	pageData       = 0
	pageIndex      = 1
	pageDictionary = 2
	pageDataV2     = 3
)

// ownHeader is the field of a page's header that describes a page of each kind.
var ownHeader = map[int]int16{pageData: 5, pageDictionary: 7, pageDataV2: 8}

type pageHeader struct {
	kind             int
	uncompressedSize int
	compressedSize   int
	// values and the encodings are those of a data page or a dictionary page.
	values             int
	encoding           Encoding
	definitionEncoding Encoding
	repetitionEncoding Encoding
	described          bool
	// The rest is a data page's of the second version, whose levels are written apart from its values and never compressed.
	definitionLength int
	repetitionLength int
	uncompressed     bool
}

// decodePageHeader reads the header a page starts with, and tells how many bytes it took.
func decodePageHeader(data []byte) (*pageHeader, int, error) {
	reader := &thriftReader{data: data}
	header := &pageHeader{kind: -1, uncompressedSize: -1, compressedSize: -1}

	inner := func(dictionary bool) error {
		header.described = true
		return reader.readStruct(func(id int16, kind byte) (bool, error) {
			switch {
			case id == 1:
				values, err := reader.int32(kind)
				header.values = int(values)
				return true, err
			case id == 2:
				encoding, err := reader.int32(kind)
				header.encoding = Encoding(encoding)
				return true, err
			case id == 3 && !dictionary:
				encoding, err := reader.int32(kind)
				header.definitionEncoding = Encoding(encoding)
				return true, err
			case id == 4 && !dictionary:
				encoding, err := reader.int32(kind)
				header.repetitionEncoding = Encoding(encoding)
				return true, err
			}
			return false, nil
		})
	}

	second := func() error {
		header.described = true
		return reader.readStruct(func(id int16, kind byte) (bool, error) {
			switch id {
			case 1:
				values, err := reader.int32(kind)
				header.values = int(values)
				return true, err
			case 4:
				encoding, err := reader.int32(kind)
				header.encoding = Encoding(encoding)
				return true, err
			case 5:
				length, err := reader.int32(kind)
				header.definitionLength = int(length)
				return true, err
			case 6:
				length, err := reader.int32(kind)
				header.repetitionLength = int(length)
				return true, err
			case 7:
				compressed, err := reader.boolean(kind)
				header.uncompressed = !compressed
				return true, err
			}
			return false, nil
		})
	}

	err := reader.readStruct(func(id int16, kind byte) (bool, error) {
		switch id {
		case 1:
			pageKind, err := reader.int32(kind)
			header.kind = int(pageKind)
			return true, err
		case 2:
			size, err := reader.int32(kind)
			header.uncompressedSize = int(size)
			return true, err
		case 3:
			size, err := reader.int32(kind)
			header.compressedSize = int(size)
			return true, err
		case 5, 7, 8:
			// A page is described by the header of its own kind, and another's says nothing of it.
			if kind != thriftStruct || id != ownHeader[header.kind] {
				return false, nil
			}
			if id == 8 {
				return true, second()
			}
			return true, inner(id == 7)
		}
		return false, nil
	})
	if err != nil {
		return nil, 0, err
	}

	if header.kind < 0 || header.uncompressedSize < 0 || header.compressedSize < 0 || header.values < 0 || header.definitionLength < 0 || header.repetitionLength < 0 {
		return nil, 0, fmt.Errorf("%w: a page without its kind or its sizes", ErrMalformed)
	}

	return header, reader.position, nil
}
