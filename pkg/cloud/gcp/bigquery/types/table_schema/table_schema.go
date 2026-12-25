package table_schema

// Schema mirrors the BigQuery REST TableSchema: the columns of a result, in the order a row's cells are in.
type Schema struct {
	Fields []*Field `json:"fields,omitzero"`
}

// Field mirrors the BigQuery REST TableFieldSchema. Fields holds the columns of a RECORD.
type Field struct {
	Name   string   `json:"name"`
	Type   string   `json:"type,omitzero"`
	Mode   string   `json:"mode,omitzero"`
	Fields []*Field `json:"fields,omitzero"`
}
