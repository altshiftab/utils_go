package connection_allowlist

import "fmt"

const (
	// ReportType is the type a Reporting API report of a violation carries.
	ReportType = "connection-allowlist"

	// DispositionEnforce is the disposition of a violation that was blocked.
	DispositionEnforce = "enforce"
	// DispositionReport is the disposition of a violation that was only reported, the allowlist
	// having come in the report-only header.
	DispositionReport = "report"

	// webRtcConnection is what a report names as the connection where what was refused was WebRTC
	// as a whole rather than a URL.
	webRtcConnection = "webrtc"
)

// ConnectionAllowlistViolationReportBody is the body of the report a browser sends for a
// connection an allowlist did not allow.
//
// Chromium 158 sends the connection and the disposition alone, the document being named by the
// report the body is in. The definition its later source carries adds the document and the allowlist
// to the body, so both are read where they are given and required of no report.
type ConnectionAllowlistViolationReportBody struct {
	// The body is written by the browser, from a draft that is still changing. What it adds is not
	// worth refusing the report over.
	//nolint:revive // The blank field is what carries what holds for the object; it is read from the type.
	_ struct{} `jsonschema:",additionalProperties:true"`

	// Url is the URL of the document, or the worker, that attempted the connection, where the body
	// names it; the report the body is in always does.
	Url string `json:"url,omitzero"`
	// Connection is the URL that was not allowed, or "webrtc".
	Connection string `json:"connection"`
	// Allowlist is the patterns of the allowlist that was violated, where the body gives them, which
	// is none for an allowlist that names nothing.
	Allowlist []string `json:"allowlist,omitzero" jsonschema:"allowlist,optional,minitems:0"`
	// Disposition is "enforce" where the connection was blocked and "report" where it was not.
	Disposition string `json:"disposition"`
}

// Message says what happened in a sentence. The URL is followed by a space, never by the period:
// what masks the URLs of a log message takes everything up to the next space for the URL, and a
// path that ends in a period is not the path a mask was written for.
func (body *ConnectionAllowlistViolationReportBody) Message() string {
	outcome := "was blocked"
	if body.Disposition == DispositionReport {
		outcome = "would have been blocked"
	}

	if body.Connection == webRtcConnection {
		return fmt.Sprintf("A WebRTC connection %s by the page's connection allowlist.", outcome)
	}

	return fmt.Sprintf("A connection to %s %s by the page's connection allowlist.", body.Connection, outcome)
}
