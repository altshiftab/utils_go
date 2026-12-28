package parquet

import (
	"fmt"
	"math"
)

// Lists is one repeated column of a row group: a list of values for every row.
//
// A list, a map's keys and a map's values are each such a column. The columns of one list, as the members of a list of groups, have the same number of elements in every row, and the n-th of one belongs with the n-th of another. Each is read on its own, so a file that is damaged or made to do harm may break that: compare their Offsets before the elements of one are looked up by those of another.
type Lists struct {
	// Offsets tells where among Values each row's elements are: row n has those from Offsets[n] up to, and not including, Offsets[n+1]. It has one more than there are rows.
	Offsets []int
	// Null marks the rows that have no list, or none of a group the list is in, as distinct from those whose list is empty. It is nil where every row has one.
	Null []bool
	// Values holds the elements of every row, one row after the other. An element is null where it, or a group between it and the list, is.
	Values *Values
}

// Len is the number of rows.
func (l *Lists) Len() int {
	if l == nil || len(l.Offsets) == 0 {
		return 0
	}
	return len(l.Offsets) - 1
}

// ReadLists reads the lists a repeated column has in a row group, both by their index, as with ReadColumn. A column of lists within lists is not read.
func (f *File) ReadLists(rowGroup int, column int) (*Lists, error) {
	group, described, chunk, err := f.chunk(rowGroup, column)
	if err != nil {
		return nil, err
	}

	if described.maxRepetition == 0 {
		// What a column is, is the file's to say, so it is told as ReadColumn tells of one that is repeated.
		return nil, fmt.Errorf("%w: column %q is not repeated, and is read with ReadColumn", ErrUnsupported, described.Name)
	}
	if described.maxRepetition > 1 {
		return nil, fmt.Errorf("%w: column %q has lists within lists", ErrUnsupported, described.Name)
	}
	// Every row says something, if only that it has no list, and no row says nothing.
	if chunk.NumValues < group.NumRows || (group.NumRows == 0 && chunk.NumValues != 0) {
		return nil, fmt.Errorf("%w: column %q has %d values in a row group of %d rows", ErrMalformed, described.Name, chunk.NumValues, group.NumRows)
	}
	// A few bytes can stand for any number of elements too.
	if chunk.NumValues > f.MaxRowGroupRows || chunk.NumValues > math.MaxInt32 {
		return nil, fmt.Errorf("%w: a column of %d values, where MaxRowGroupRows allows %d", ErrUnsupported, chunk.NumValues, min(f.MaxRowGroupRows, math.MaxInt32))
	}

	reader := &chunkReader{column: described, chunk: chunk, total: int(chunk.NumValues), maxRows: f.MaxRowGroupRows, maxPageSize: f.MaxPageSize}
	values, err := f.read(reader)
	if err != nil {
		return nil, fmt.Errorf("row group %d, column %q: %w", rowGroup, described.Name, err)
	}

	if int64(len(reader.offsets)) != group.NumRows {
		return nil, fmt.Errorf("%w: row group %d, column %q: lists for %d rows of %d", ErrMalformed, rowGroup, described.Name, len(reader.offsets), group.NumRows)
	}

	reader.offsets = append(reader.offsets, reader.elements)
	lists := &Lists{Offsets: reader.offsets, Values: values}
	if reader.anyNullList {
		lists.Null = reader.nullLists
	}

	return lists, nil
}

// lists takes a page's lists from its levels, and leaves of the definition levels those of elements: a row with no elements has a level that says so, and no element.
func (c *chunkReader) lists(repetition []byte, count int) error {
	var err error
	// A list that is in no other has a level of 0 where a row starts and of 1 where it goes on: one bit.
	if c.repetitions, err = decodeHybrid(c.repetitions[:0], repetition, 1, count); err != nil {
		return err
	}

	repeated := uint32(c.column.repeatedDefinition) //nolint:gosec // A schema nests no deeper than maxSchemaDepth.
	elements := c.levels[:0]

	for index, continues := range c.repetitions {
		level := c.levels[index]

		if continues == 0 {
			// One level short of an element is a list with nothing in it, and less than that is no list.
			null := level+1 < repeated
			c.offsets = append(c.offsets, c.elements)
			c.nullLists = append(c.nullLists, null)
			c.anyNullList = c.anyNullList || null
		} else if len(c.offsets) == 0 || c.offsets[len(c.offsets)-1] == c.elements || level < repeated {
			// A row may go on in the next page, but only one that has an element can, and only with another.
			return fmt.Errorf("%w: a list that goes on where there is none", ErrMalformed)
		}

		if level >= repeated {
			elements = append(elements, level)
			c.elements++
		}
	}

	c.levels = elements

	return nil
}
