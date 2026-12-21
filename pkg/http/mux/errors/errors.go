package errors

import (
	"errors"
	"fmt"
)

var (
	ErrNoResponseWritten           = errors.New("no response was written")
	ErrNoResponseWriterFlusher     = errors.New("no response writer flusher")
	ErrTransferEncodingAlreadySet  = errors.New("transfer encoding already set")
	ErrUnusableMuxSpecification    = errors.New("unusable mux specification")
	ErrCouldNotObtainHttpContext   = errors.New("could not obtain http context")
	ErrContentEncodingToDataNotOk  = errors.New("content encoding to data not ok")
	ErrUnusableResponseError       = errors.New("unusable response error")
	ErrMultipleResponseErrorErrors = fmt.Errorf("%w: multiple response error errors", ErrUnusableMuxSpecification)
	ErrUnexpectedResponseErrorType = fmt.Errorf("%w: unexpected response error type", ErrUnusableResponseError)
	ErrUnexpectedContentEncoding   = errors.New("unexpected content encoding")
	ErrUnsupportedFileExtension    = errors.New("unsupported file extension")
	ErrMisdirectedRequest          = errors.New("misdirected request")
)

// What Mux.Validate refuses an endpoint for, each of them an unusable mux specification.
var (
	// ErrEndpointWithoutAuthentication is an endpoint that is not public and has no authentication
	// parser: declared as needing a credential, with nothing to require one.
	ErrEndpointWithoutAuthentication = fmt.Errorf("%w: non-public endpoint without authentication parser", ErrUnusableMuxSpecification)
	// ErrPublicEndpointWithAuthentication is an endpoint that is public and has an authentication
	// parser: what reads Public, a shared cache among them, is told the wrong thing about it.
	ErrPublicEndpointWithAuthentication = fmt.Errorf("%w: public endpoint with an authentication parser", ErrUnusableMuxSpecification)
	// ErrEndpointReplaced is an endpoint added where another of the same path and method already was.
	ErrEndpointReplaced = fmt.Errorf("%w: endpoint replaced by another of its path and method", ErrUnusableMuxSpecification)
)
