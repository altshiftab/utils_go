package query_response

import (
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/error_proto"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/job_reference"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/table_row"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/table_schema"
)

// Response mirrors what the BigQuery REST QueryResponse and GetQueryResultsResponse share: the answer to jobs.query
// and to jobs.getQueryResults.
type Response struct {
	// JobComplete is false when the server stopped waiting before the query finished. Nothing but JobReference is
	// then set, and the result is asked for again by it.
	JobComplete  bool                     `json:"jobComplete,omitzero"`
	JobReference *job_reference.Reference `json:"jobReference,omitzero"`
	Schema       *table_schema.Schema     `json:"schema,omitzero"`
	// Rows is one page of the result. PageToken asks for the next, and is empty at the last.
	Rows      []*table_row.Row `json:"rows,omitzero"`
	PageToken string           `json:"pageToken,omitzero"`
	TotalRows uint64           `json:"totalRows,omitzero,string"`
	// TotalBytesProcessed is what the query scanned, or, of a dry run, would scan.
	TotalBytesProcessed int64 `json:"totalBytesProcessed,omitzero,string"`
	// TotalBytesBilled is absent from jobs.getQueryResults.
	TotalBytesBilled int64 `json:"totalBytesBilled,omitzero,string"`
	CacheHit         bool  `json:"cacheHit,omitzero"`
	// Errors holds what went wrong without failing the query, which a failed one answers with an HTTP error instead.
	Errors []*error_proto.ErrorProto `json:"errors,omitzero"`
}
