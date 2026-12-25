package query_request

import "github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/query_parameter"

// ParameterModeNamed is the parameter mode of a query that names its parameters, as @name.
const ParameterModeNamed = "NAMED"

// Request mirrors the BigQuery REST QueryRequest, the body of jobs.query.
type Request struct {
	Query string `json:"query"`
	// UseLegacySql is a pointer because the API takes a query for legacy SQL when the field is left out.
	UseLegacySql *bool `json:"useLegacySql,omitzero"`
	// DryRun has the query planned but not run: the response says what it would scan, and nothing is billed.
	DryRun bool `json:"dryRun,omitzero"`
	// MaximumBytesBilled has the query fail, unbilled, rather than bill more than this.
	MaximumBytesBilled int64 `json:"maximumBytesBilled,omitzero,string"`
	// TimeoutMs is how long the server waits for the query before answering that it is not complete yet.
	TimeoutMs int `json:"timeoutMs,omitzero"`
	// MaxResults is the most rows in a page of the result.
	MaxResults      int                          `json:"maxResults,omitzero"`
	Location        string                       `json:"location,omitzero"`
	ParameterMode   string                       `json:"parameterMode,omitzero"`
	QueryParameters []*query_parameter.Parameter `json:"queryParameters,omitzero"`
	UseQueryCache   *bool                        `json:"useQueryCache,omitzero"`
}

// NewStandardSql returns a request for a query in GoogleSQL, with its named parameters.
func NewStandardSql(query string, parameters ...*query_parameter.Parameter) *Request {
	request := &Request{Query: query, UseLegacySql: new(false)}
	if len(parameters) != 0 {
		request.ParameterMode = ParameterModeNamed
		request.QueryParameters = parameters
	}

	return request
}
