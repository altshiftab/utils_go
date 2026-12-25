package job

import "github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/job_reference"

// JobTypeQuery is the job type of a query, among the load, extract and copy jobs a project also has.
const JobTypeQuery = "QUERY"

// Job mirrors the part of the BigQuery REST Job that jobs.list gives of each job: what it was, and what it cost.
type Job struct {
	Id            string                   `json:"id,omitzero"`
	JobReference  *job_reference.Reference `json:"jobReference,omitzero"`
	Configuration *Configuration           `json:"configuration,omitzero"`
	Statistics    *Statistics              `json:"statistics,omitzero"`
	Status        *Status                  `json:"status,omitzero"`
	// UserEmail is who ran the job. It is the one field the API names with an underscore.
	UserEmail string `json:"user_email,omitzero"`
}

// Configuration mirrors the part of the BigQuery REST JobConfiguration that tells jobs apart.
type Configuration struct {
	JobType string `json:"jobType,omitzero"`
	DryRun  bool   `json:"dryRun,omitzero"`
}

// Statistics mirrors the part of the BigQuery REST JobStatistics that says when a job was made and what it scanned.
type Statistics struct {
	// CreationTime is in milliseconds since the epoch.
	CreationTime        int64            `json:"creationTime,omitzero,string"`
	TotalBytesProcessed int64            `json:"totalBytesProcessed,omitzero,string"`
	Query               *QueryStatistics `json:"query,omitzero"`
}

// QueryStatistics mirrors the part of the BigQuery REST JobStatistics2 that says what a query cost.
type QueryStatistics struct {
	// TotalBytesBilled is what the query was billed for: nothing where it failed or was answered from the cache.
	TotalBytesBilled    int64 `json:"totalBytesBilled,omitzero,string"`
	TotalBytesProcessed int64 `json:"totalBytesProcessed,omitzero,string"`
	CacheHit            bool  `json:"cacheHit,omitzero"`
}

// Status mirrors the part of the BigQuery REST JobStatus that says how far a job has come: PENDING, RUNNING or DONE.
type Status struct {
	State string `json:"state,omitzero"`
}

// BytesBilled is what the job was billed for as a query, and zero for a job that is none or has no statistics.
func (job *Job) BytesBilled() int64 {
	if job == nil || job.Statistics == nil || job.Statistics.Query == nil {
		return 0
	}

	return job.Statistics.Query.TotalBytesBilled
}
