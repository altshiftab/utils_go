package transport

import (
	"net/http"
	"slices"

	"github.com/altshiftab/utils_go/pkg/oauth2/types/token_source"
)

// TokenError is a request's failure to get a token from its Source, before anything was sent. It lets a retry policy
// tell a credential that was refused -- a refresh token revoked, or awaiting reauthentication -- which every attempt
// will meet alike, from a network that failed once.
type TokenError struct {
	Err error
}

func (e *TokenError) Error() string {
	if e.Err == nil {
		return "token"
	}
	return "token: " + e.Err.Error()
}

func (e *TokenError) Unwrap() error {
	return e.Err
}

// Transport is an http.RoundTripper that makes OAuth2-authenticated requests.
// It obtains a token from Source before each request and sets the Authorization header, and, when Source is a
// token_source.HeaderSource, the headers it asks for that the request does not already set.
type Transport struct {
	// Source supplies tokens for authenticating requests.
	Source token_source.TokenSource

	// Base is the underlying RoundTripper. If nil, http.DefaultTransport is used.
	Base http.RoundTripper
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	tok, err := t.Source.Token()
	if err != nil {
		return nil, &TokenError{Err: err}
	}

	req2 := req.Clone(req.Context())
	tok.SetAuthHeader(req2)

	if headerSource, ok := t.Source.(token_source.HeaderSource); ok {
		for name, values := range headerSource.Header() {
			// A header the caller set itself is the caller's choice, and stays.
			name = http.CanonicalHeaderKey(name)
			if _, set := req2.Header[name]; !set {
				req2.Header[name] = slices.Clone(values)
			}
		}
	}

	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}

	return base.RoundTrip(req2)
}
