package job_list

import "github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/job"

// List mirrors the BigQuery REST JobList, a page of the answer to jobs.list.
type List struct {
	Jobs          []*job.Job `json:"jobs,omitzero"`
	NextPageToken string     `json:"nextPageToken,omitzero"`
}
