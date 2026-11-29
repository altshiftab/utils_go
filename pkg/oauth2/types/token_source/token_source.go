package token_source

import (
	"net/http"
	"sync"

	oauth2Token "github.com/altshiftab/utils_go/pkg/oauth2/types/token"
)

type TokenSource interface {
	Token() (*oauth2Token.Token, error)
}

// HeaderSource is a TokenSource whose credentials ask for headers of their own on every request they authenticate, as
// a Google credentials file naming a quota project asks for x-goog-user-project. transport.Transport sends them, unless
// the request sets the header itself. A caller that wants none of them gives the Transport the source wrapped in a type
// of its own that has no Header method, such as struct{ token_source.TokenSource }{source}.
type HeaderSource interface {
	Header() http.Header
}

type StaticTokenSource struct {
	t *oauth2Token.Token
}

func (s *StaticTokenSource) Token() (*oauth2Token.Token, error) {
	return s.t, nil
}

// NewStatic returns a TokenSource that always returns the same oauth2Token.
func NewStatic(t *oauth2Token.Token) TokenSource {
	return &StaticTokenSource{t: t}
}

type ReusableTokenSource struct {
	TokenSource TokenSource
	mu          sync.Mutex
	token       *oauth2Token.Token
}

func (s *ReusableTokenSource) Token() (*oauth2Token.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.token != nil && s.token.Valid() {
		return s.token, nil
	}

	t, err := s.TokenSource.Token()
	if err != nil {
		return nil, err
	}

	s.token = t
	return t, nil
}

// Header passes on the headers of the source it reuses tokens from, so that wrapping a source in it loses none of them.
func (s *ReusableTokenSource) Header() http.Header {
	if headerSource, ok := s.TokenSource.(HeaderSource); ok {
		return headerSource.Header()
	}

	return nil
}

// NewReusable returns a TokenSource that caches the token from src
// and refreshes it when expired.
func NewReusable(t *oauth2Token.Token, src TokenSource) TokenSource {
	return &ReusableTokenSource{
		token:       t,
		TokenSource: src,
	}
}
