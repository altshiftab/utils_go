package query_parameter

// Parameter mirrors the BigQuery REST QueryParameter. A value goes into a query through one of these rather than
// into its text, where it would be read as SQL.
type Parameter struct {
	Name           string `json:"name,omitzero"`
	ParameterType  *Type  `json:"parameterType"`
	ParameterValue *Value `json:"parameterValue"`
}

// Type mirrors the scalar part of the BigQuery REST QueryParameterType.
type Type struct {
	Type string `json:"type"`
}

// Value mirrors the scalar part of the BigQuery REST QueryParameterValue.
type Value struct {
	Value string `json:"value"`
}

// NewString returns the STRING parameter a query names @name.
func NewString(name string, value string) *Parameter {
	return &Parameter{
		Name:           name,
		ParameterType:  &Type{Type: "STRING"},
		ParameterValue: &Value{Value: value},
	}
}
