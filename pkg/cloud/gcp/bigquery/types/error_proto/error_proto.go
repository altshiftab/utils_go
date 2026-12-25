package error_proto

// ErrorProto mirrors the BigQuery REST ErrorProto: one error or warning of a job.
type ErrorProto struct {
	Reason    string `json:"reason,omitzero"`
	Location  string `json:"location,omitzero"`
	DebugInfo string `json:"debugInfo,omitzero"`
	Message   string `json:"message,omitzero"`
}
