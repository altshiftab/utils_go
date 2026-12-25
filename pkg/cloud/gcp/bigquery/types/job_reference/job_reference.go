package job_reference

// Reference mirrors the BigQuery REST JobReference: what a job is asked for again by. The location has to go with the
// id, since a job is looked for only where the request says it ran.
type Reference struct {
	ProjectId string `json:"projectId,omitzero"`
	JobId     string `json:"jobId,omitzero"`
	Location  string `json:"location,omitzero"`
}
