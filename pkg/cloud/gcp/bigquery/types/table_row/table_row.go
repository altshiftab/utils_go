package table_row

// Row mirrors the BigQuery REST TableRow: a cell for each field of the schema, in its order.
type Row struct {
	F []*Cell `json:"f,omitzero"`
}

// Cell mirrors the BigQuery REST TableCell. V is nil for NULL, a string for a scalar of whatever type (a TIMESTAMP
// comes as its seconds since the epoch, an INT64 as its digits), a []any of cells for a REPEATED field, and a
// map[string]any holding "f" for a RECORD.
type Cell struct {
	V any `json:"v"`
}

// String is the cell's scalar value, and whether it has one: not for NULL, a REPEATED field or a RECORD.
func (cell *Cell) String() (string, bool) {
	if cell == nil {
		return "", false
	}
	value, ok := cell.V.(string)

	return value, ok
}
