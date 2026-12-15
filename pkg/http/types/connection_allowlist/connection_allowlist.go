// Package connection_allowlist is the Connection-Allowlist header of the WICG's Connection
// Allowlists draft, https://wicg.github.io/connection-allowlists/: the list of URL patterns a
// document, or a worker, may connect to. Unlike a content security policy it does not tell a
// script from an image: whatever the request is for, it leaves the page or it does not.
//
// The draft is one a community group is still writing, and what is here follows it as it stood in
// December 2026.
package connection_allowlist

import (
	"errors"
	"fmt"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	"github.com/altshiftab/utils_go/pkg/http/structured_field"
)

const (
	// HeaderName is the header whose allowlist is enforced.
	HeaderName = "Connection-Allowlist"
	// ReportOnlyHeaderName is the header whose allowlist is only reported against: a connection it
	// does not allow is made all the same.
	ReportOnlyHeaderName = "Connection-Allowlist-Report-Only"

	responseOriginToken    = "response-origin"
	reportToParameterName  = "report-to"
	redirectsParameterName = "redirects"
	webRtcParameterName    = "webrtc"
	allowToken             = "allow"
	blockToken             = "block"
)

var (
	// ErrNoAllowlist is returned for a header that parses and says nothing: an empty one.
	ErrNoAllowlist = errors.New("no allowlist")
	// ErrNotInnerList is returned for a header whose first member is not a parenthesized list,
	// such as a pattern given bare.
	ErrNotInnerList = errors.New("allowlist is not an inner list")
)

// ConnectionAllowlist is what one Connection-Allowlist header says. The zero value allows nothing:
// no connection, no redirect and no WebRTC.
type ConnectionAllowlist struct {
	// ResponseOrigin allows the origin the response carrying the header came from, which the
	// header names with the token response-origin rather than by spelling the origin out.
	ResponseOrigin bool
	// Patterns are the URL patterns connections are allowed to, in the URL Pattern syntax:
	// "https://cdn.example", "https://*.example", "https://api.example:*". A WebSocket is matched
	// by an http or https pattern, never by a ws or wss one.
	//
	// They are kept as they are written. Nothing here compiles a pattern, so one a browser would
	// refuse, and so leave out of the allowlist, is not told from one it takes.
	Patterns []string
	// ReportTo names the Reporting API endpoint violations are reported to, as the
	// Reporting-Endpoints header declares it. Nothing is reported where it is empty.
	ReportTo string
	// AllowRedirects lets a request that was allowed follow redirects, wherever they lead: the
	// allowlist is checked against the first URL only. Without it a redirect is refused, even one
	// to a URL the allowlist names.
	AllowRedirects bool
	// AllowWebRtc lets the document open WebRTC connections, which no pattern can describe and
	// which are otherwise all refused.
	AllowWebRtc bool
}

// Serialize writes the allowlist as the value of either header. It fails for what the header
// cannot carry: a pattern that is not printable ASCII, or an endpoint name that is not a token.
func (allowlist *ConnectionAllowlist) Serialize() (string, error) {
	if allowlist == nil {
		return "", altshiftErrors.NewWithTrace(nil_error.New("connection allowlist"))
	}

	innerList := &structured_field.InnerList{}

	if allowlist.ResponseOrigin {
		innerList.Items = append(
			innerList.Items,
			&structured_field.Item{Value: structured_field.Token(responseOriginToken)},
		)
	}
	for _, pattern := range allowlist.Patterns {
		innerList.Items = append(innerList.Items, &structured_field.Item{Value: pattern})
	}

	if allowlist.ReportTo != "" {
		innerList.Parameters = append(
			innerList.Parameters,
			&structured_field.Parameter{Key: reportToParameterName, Value: structured_field.Token(allowlist.ReportTo)},
		)
	}
	// Blocking is what the absence of either parameter means, so only allowing is said.
	if allowlist.AllowRedirects {
		innerList.Parameters = append(
			innerList.Parameters,
			&structured_field.Parameter{Key: redirectsParameterName, Value: structured_field.Token(allowToken)},
		)
	}
	if allowlist.AllowWebRtc {
		innerList.Parameters = append(
			innerList.Parameters,
			&structured_field.Parameter{Key: webRtcParameterName, Value: structured_field.Token(allowToken)},
		)
	}

	value, err := structured_field.SerializeList(structured_field.List{innerList})
	if err != nil {
		return "", altshiftErrors.New(fmt.Errorf("structured field serialize list: %w", err), allowlist)
	}

	return value, nil
}

// isAllowed reads a redirects or webrtc parameter. Only a token says anything, and every token but
// "block" allows, so that a value a later draft adds is not taken for the stricter one.
func isAllowed(parameters structured_field.Parameters, name string) bool {
	value, _ := parameters.Get(name)
	token, ok := value.(structured_field.Token)

	return ok && token != blockToken
}

// Parse reads the value of a Connection-Allowlist or Connection-Allowlist-Report-Only header as a
// browser does, which is leniently: a member of the list that is neither a string nor
// response-origin is skipped, as is a parameter this does not know or whose value is not a token,
// and only the first allowlist of several counts.
//
// An error is returned for a header that holds no allowlist: a value that is not a structured
// field list (altshiftErrors.ErrSyntaxError), an empty one (ErrNoAllowlist), and one whose first
// member is not an inner list (ErrNotInnerList). None of them says the header does nothing. The
// draft has a browser apply no allowlist for one, but Chromium, the one browser with the header,
// does so only for an empty value: any other it cannot read is an allowlist that names nothing,
// which enforced refuses every connection.
//
// A header given on several lines is joined with a comma first.
func Parse(data []byte) (*ConnectionAllowlist, error) {
	list, err := structured_field.ParseList(data)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("structured field parse list: %w", err), data)
	}
	if len(list) == 0 {
		return nil, altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: %w", altshiftErrors.ErrSemanticError, ErrNoAllowlist),
			data,
		)
	}

	innerList, ok := list[0].(*structured_field.InnerList)
	if !ok || innerList == nil {
		return nil, altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: %w", altshiftErrors.ErrSemanticError, ErrNotInnerList),
			data,
		)
	}

	allowlist := &ConnectionAllowlist{}

	for _, item := range innerList.Items {
		if item == nil {
			continue
		}

		switch value := item.Value.(type) {
		case string:
			allowlist.Patterns = append(allowlist.Patterns, value)
		case structured_field.Token:
			if value == responseOriginToken {
				allowlist.ResponseOrigin = true
			}
		}
	}

	if reportTo, _ := innerList.Parameters.Get(reportToParameterName); reportTo != nil {
		if token, ok := reportTo.(structured_field.Token); ok {
			allowlist.ReportTo = string(token)
		}
	}
	allowlist.AllowRedirects = isAllowed(innerList.Parameters, redirectsParameterName)
	allowlist.AllowWebRtc = isAllowed(innerList.Parameters, webRtcParameterName)

	return allowlist, nil
}
