package content_security_policy

import (
	"reflect"
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	csp "github.com/altshiftab/utils_go/pkg/http/types/content_security_policy"
)

func TestConnectionAllowlist(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		// policy is the policy as a header says it; empty for no policy at all.
		policy   string
		expected *connection_allowlist.ConnectionAllowlist
	}{
		{
			name:     "no policy lets nothing through",
			expected: &connection_allowlist.ConnectionAllowlist{},
		},
		{
			name:     "a policy of its own origin alone",
			policy:   "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'",
			expected: &connection_allowlist.ConnectionAllowlist{ResponseOrigin: true},
		},
		{
			name:     "a policy that names nothing",
			policy:   "default-src 'none'",
			expected: &connection_allowlist.ConnectionAllowlist{},
		},
		{
			name: "each host a directive names, once and in the order they are named",
			policy: "default-src 'self'; connect-src 'self' https://login.example https://*.tenant.example; " +
				"img-src 'self' https://*.tenant.example https://monitor.example; frame-src https://sign.example blob:",
			expected: &connection_allowlist.ConnectionAllowlist{
				ResponseOrigin: true,
				Patterns: []string{
					"https://login.example",
					"https://*.tenant.example",
					"https://monitor.example",
					"https://sign.example",
				},
			},
		},
		{
			// Who may frame the document, and what its relative addresses are read against, are not
			// connections the document makes.
			name:     "frame-ancestors and base-uri name nothing the document reaches",
			policy:   "default-src 'none'; frame-ancestors 'self' https://parent.example; base-uri https://base.example",
			expected: &connection_allowlist.ConnectionAllowlist{},
		},
		{
			name:   "where a form posts is somewhere the document navigates",
			policy: "default-src 'none'; form-action https://forms.example",
			expected: &connection_allowlist.ConnectionAllowlist{
				Patterns: []string{"https://forms.example"},
			},
		},
		{
			name:   "a port, and a path beneath which everything is let through",
			policy: "connect-src https://api.example:8443/v1/ https://api.example/exact http://localhost:*",
			expected: &connection_allowlist.ConnectionAllowlist{
				Patterns: []string{
					"https://api.example:8443/v1/*",
					"https://api.example/exact",
					"http://localhost:*",
				},
			},
		},
		{
			// A browser checks a WebSocket as the HTTP request that opens it.
			name:   "a websocket is the http connection it is opened as",
			policy: "connect-src wss://live.example ws://plain.example https://live.example",
			expected: &connection_allowlist.ConnectionAllowlist{
				Patterns: []string{"https://live.example", "http://plain.example"},
			},
		},
		{
			name:   "a source without a scheme is the document's own, taken as https",
			policy: "img-src cdn.example *.images.example",
			expected: &connection_allowlist.ConnectionAllowlist{
				Patterns: []string{"https://cdn.example", "https://*.images.example"},
			},
		},
		{
			name:   "a scheme of the network is every host under it, and any other is no connection",
			policy: "img-src https: data: blob:; connect-src wss:",
			expected: &connection_allowlist.ConnectionAllowlist{
				Patterns: []string{"https://*"},
			},
		},
		{
			name:     "nonces, hashes and other keywords name no server",
			policy:   "script-src 'nonce-abc' 'sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=' 'strict-dynamic' 'unsafe-inline'",
			expected: &connection_allowlist.ConnectionAllowlist{},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var policy *csp.ContentSecurityPolicy
			if testCase.policy != "" {
				var err error
				policy, err = csp.Parse([]byte(testCase.policy))
				if err != nil {
					t.Fatalf("parse: %v", err)
				}
			}

			allowlist := ConnectionAllowlist(policy)
			if !reflect.DeepEqual(allowlist, testCase.expected) {
				t.Errorf("got %+v, want %+v", allowlist, testCase.expected)
			}

			// What is derived has to be something the header can say.
			if _, err := allowlist.Serialize(); err != nil {
				t.Errorf("serialize: %v", err)
			}
		})
	}
}

func TestHostSourcePattern(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		hostSource *csp.HostSource
		expected   string
	}{
		{name: "nil"},
		{name: "no host", hostSource: &csp.HostSource{Scheme: "https"}},
		{name: "a scheme nothing connects under", hostSource: &csp.HostSource{Scheme: "blob", Host: "example.com"}},
		{name: "the root path is every path", hostSource: &csp.HostSource{Scheme: "https", Host: "example.com", Path: "/"}, expected: "https://example.com"},
		{
			// A colon names a group in a URL pattern, and an asterisk is a wildcard there.
			name:       "what a pattern reads as syntax is the path's own",
			hostSource: &csp.HostSource{Scheme: "https", Host: "example.com", Path: "/a:b/c*(d)/"},
			expected:   `https://example.com/a\:b/c\*\(d\)/*`,
		},
		{name: "an uppercase scheme", hostSource: &csp.HostSource{Scheme: "WSS", Host: "example.com"}, expected: "https://example.com"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if pattern := hostSourcePattern(testCase.hostSource); pattern != testCase.expected {
				t.Errorf("got %q, want %q", pattern, testCase.expected)
			}
		})
	}
}
