package service

import (
	"errors"
	"fmt"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftMux "github.com/altshiftab/utils_go/pkg/http/mux"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
)

// ErrNoConnectionAllowlist is what a service made without a connection allowlist answers when asked
// to say another: whether one is enforced, and where its violations are reported, are decided where
// the service is made.
var ErrNoConnectionAllowlist = errors.New("the service has no connection allowlist")

// connectionAllowlistHeader is the header the service's documents would say the given allowlist in:
// the one the service says its own in, enforced or not, with violations reported where the service's
// own are. The allowlist is copied rather than changed, being the caller's.
func connectionAllowlistHeader(
	mux *altshiftMux.Mux,
	allowlist *connection_allowlist.ConnectionAllowlist,
) (string, string, error) {
	if mux == nil {
		return "", "", altshiftErrors.NewWithTrace(nil_error.New("mux"))
	}
	if allowlist == nil {
		return "", "", altshiftErrors.NewWithTrace(nil_error.New("connection allowlist"))
	}

	defaultDocumentHeaders := mux.DefaultDocumentHeaders

	headerName := connection_allowlist.HeaderName
	current, ok := defaultDocumentHeaders[headerName]
	if !ok {
		headerName = connection_allowlist.ReportOnlyHeaderName
		current, ok = defaultDocumentHeaders[headerName]
	}
	if !ok {
		return "", "", altshiftErrors.NewWithTrace(ErrNoConnectionAllowlist)
	}

	currentAllowlist, err := connection_allowlist.Parse([]byte(current))
	if err != nil {
		return "", "", altshiftErrors.New(fmt.Errorf("connection allowlist parse: %w", err), current)
	}
	if currentAllowlist == nil {
		return "", "", altshiftErrors.NewWithTrace(nil_error.New("current connection allowlist"))
	}

	patchedAllowlist := *allowlist
	if reportTo := currentAllowlist.ReportTo; reportTo != "" {
		patchedAllowlist.ReportTo = reportTo
	}

	value, err := patchedAllowlist.Serialize()
	if err != nil {
		return "", "", altshiftErrors.New(fmt.Errorf("connection allowlist serialize: %w", err), patchedAllowlist)
	}

	return headerName, value, nil
}

// SetConnectionAllowlist replaces the allowlist the service's documents are served with, the one
// WithConnectionAllowlist gave it. It is for a service whose allowlist follows from something that
// is known only once the service is made -- the content security policy its mux ends up with, as
// content_security_policy.ConnectionAllowlist reads it.
//
// Whether the allowlist is enforced, and where violations of it are reported, stay as the service
// was made with: the mode is one decision, taken in one place. A service made without an allowlist
// is given none here, and answers with ErrNoConnectionAllowlist.
func SetConnectionAllowlist(mux *altshiftMux.Mux, allowlist *connection_allowlist.ConnectionAllowlist) error {
	headerName, value, err := connectionAllowlistHeader(mux, allowlist)
	if err != nil {
		return err
	}

	mux.DefaultDocumentHeaders[headerName] = value

	return nil
}

// ConnectionAllowlistHeader is the header for one document to say an allowlist of its own in,
// in place of the one the service's other documents are served with. A document served under a
// content security policy of its own reaches other servers than the rest, and so needs an allowlist
// of its own too.
//
// It is said the way the service says its own -- enforced or not, reported to the same endpoint --
// and answers with ErrNoConnectionAllowlist for a service made without one.
func ConnectionAllowlistHeader(
	mux *altshiftMux.Mux,
	allowlist *connection_allowlist.ConnectionAllowlist,
) (*response.HeaderEntry, error) {
	headerName, value, err := connectionAllowlistHeader(mux, allowlist)
	if err != nil {
		return nil, err
	}

	return &response.HeaderEntry{Name: headerName, Value: value, Overwrite: true}, nil
}
