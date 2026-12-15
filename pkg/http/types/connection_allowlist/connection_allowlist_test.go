package connection_allowlist

import (
	"errors"
	"reflect"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

func TestParse(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		header   string
		expected *ConnectionAllowlist
	}{
		{
			// The draft's introductory example.
			name:   "response origin, patterns and a reporting endpoint",
			header: `(response-origin "https://cdn.example" "https://*.example.:tld" "https://api.example:*"); report-to=ReportingAPIEndpoint`,
			expected: &ConnectionAllowlist{
				ResponseOrigin: true,
				Patterns:       []string{"https://cdn.example", "https://*.example.:tld", "https://api.example:*"},
				ReportTo:       "ReportingAPIEndpoint",
			},
		},
		{
			name:     "a single pattern blocks redirects and webrtc",
			header:   `("https://api.example")`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "redirects allowed",
			header:   `("https://api.example");redirects=allow`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}, AllowRedirects: true},
		},
		{
			// The draft has a token it does not know allow, for what a later one adds.
			name:     "an unknown redirects token allows",
			header:   `("https://api.example");redirects=some-future-policy`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}, AllowRedirects: true},
		},
		{
			name:     "redirects blocked by name",
			header:   `("https://api.example");redirects=block`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "a redirects value that is not a token says nothing",
			header:   `("https://api.example");redirects="allow"`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "a redirects parameter without a value says nothing",
			header:   `("https://api.example");redirects`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "webrtc allowed",
			header:   `("https://api.example"); webrtc=allow`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}, AllowWebRtc: true},
		},
		{
			name:     "webrtc blocked by name",
			header:   `("https://api.example"); webrtc=block`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "a reporting endpoint that is not a token is ignored",
			header:   `("https://api.example"); report-to="endpoint"`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "an empty allowlist allows nothing",
			header:   `()`,
			expected: &ConnectionAllowlist{},
		},
		{
			name:     "response origin after a pattern",
			header:   `("https://good.example" response-origin)`,
			expected: &ConnectionAllowlist{ResponseOrigin: true, Patterns: []string{"https://good.example"}},
		},
		{
			name:     "members that are neither a string nor response-origin are skipped",
			header:   `(self 1 ?1 "https://api.example" :aGk=: 1.5)`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "parameters of a member and unknown parameters of the list are ignored",
			header:   `("https://api.example";strict response-origin;q=1);future=1;webrtc=allow`,
			expected: &ConnectionAllowlist{ResponseOrigin: true, Patterns: []string{"https://api.example"}, AllowWebRtc: true},
		},
		{
			// A pattern without its quotes is a well-formed token, which is no pattern at all.
			name:     "an unquoted pattern is skipped",
			header:   `(https://api.example)`,
			expected: &ConnectionAllowlist{},
		},
		{
			name:     "only the first allowlist counts",
			header:   `("https://api.example"), ("https://other.example");redirects=allow, token`,
			expected: &ConnectionAllowlist{Patterns: []string{"https://api.example"}},
		},
		{
			name:     "a parameter given twice has its last value",
			header:   `();redirects=allow;redirects=block`,
			expected: &ConnectionAllowlist{},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			allowlist, err := Parse([]byte(testCase.header))
			if err != nil {
				t.Fatalf("Parse(%q): %v", testCase.header, err)
			}
			if !reflect.DeepEqual(allowlist, testCase.expected) {
				t.Errorf("Parse(%q) = %+v, want %+v", testCase.header, allowlist, testCase.expected)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		header   string
		expected error
	}{
		{name: "empty", header: "", expected: ErrNoAllowlist},
		{name: "only spaces", header: "  ", expected: ErrNoAllowlist},
		{name: "a bare pattern", header: `"https://api.example"`, expected: ErrNotInnerList},
		{name: "a bare token before the allowlist", header: `response-origin, ("https://api.example")`, expected: ErrNotInnerList},
		{name: "an unclosed list", header: `("https://api.example"`, expected: altshiftErrors.ErrSyntaxError},
		{name: "patterns separated by commas", header: `("https://api.example", "https://cdn.example")`, expected: altshiftErrors.ErrSyntaxError},
		{name: "a pattern that is not ascii", header: `("https://exämple.example")`, expected: altshiftErrors.ErrSyntaxError},
		{name: "a later member that does not parse", header: `("https://api.example"), (`, expected: altshiftErrors.ErrSyntaxError},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			allowlist, err := Parse([]byte(testCase.header))
			if !errors.Is(err, testCase.expected) {
				t.Errorf("Parse(%q) = %+v, %v, want the error %v", testCase.header, allowlist, err, testCase.expected)
			}
		})
	}
}

func TestSerialize(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		allowlist *ConnectionAllowlist
		expected  string
	}{
		{
			name:      "the zero value allows nothing",
			allowlist: &ConnectionAllowlist{},
			expected:  `()`,
		},
		{
			name:      "response origin alone",
			allowlist: &ConnectionAllowlist{ResponseOrigin: true},
			expected:  `(response-origin)`,
		},
		{
			name: "everything",
			allowlist: &ConnectionAllowlist{
				ResponseOrigin: true,
				Patterns:       []string{"https://cdn.example", "https://*.example.:tld", "https://api.example:*"},
				ReportTo:       "connection-allowlist-endpoint",
				AllowRedirects: true,
				AllowWebRtc:    true,
			},
			expected: `(response-origin "https://cdn.example" "https://*.example.:tld" "https://api.example:*");report-to=connection-allowlist-endpoint;redirects=allow;webrtc=allow`,
		},
		{
			name:      "a pattern with a quote and a backslash",
			allowlist: &ConnectionAllowlist{Patterns: []string{`https://api.example/a"b\d+`}},
			expected:  `("https://api.example/a\"b\\d+")`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			serialized, err := testCase.allowlist.Serialize()
			if err != nil {
				t.Fatalf("Serialize: %v", err)
			}
			if serialized != testCase.expected {
				t.Errorf("Serialize() = %q, want %q", serialized, testCase.expected)
			}

			// What is written is read back as what it was written from.
			parsed, err := Parse([]byte(serialized))
			if err != nil {
				t.Fatalf("Parse(%q): %v", serialized, err)
			}
			if !reflect.DeepEqual(parsed, testCase.allowlist) {
				t.Errorf("Parse(%q) = %+v, want %+v", serialized, parsed, testCase.allowlist)
			}
		})
	}
}

func TestSerializeErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		allowlist *ConnectionAllowlist
	}{
		{name: "nil", allowlist: nil},
		{name: "a pattern that is not ascii", allowlist: &ConnectionAllowlist{Patterns: []string{"https://exämple.example"}}},
		{name: "a pattern with a line break", allowlist: &ConnectionAllowlist{Patterns: []string{"https://api.example\r\nSet-Cookie: a=b"}}},
		{name: "an endpoint name with a space", allowlist: &ConnectionAllowlist{ReportTo: "my endpoint"}},
		{name: "an endpoint name that injects a parameter", allowlist: &ConnectionAllowlist{ReportTo: "endpoint;redirects=allow"}},
		{name: "an endpoint name that begins with a digit", allowlist: &ConnectionAllowlist{ReportTo: "1endpoint"}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if serialized, err := testCase.allowlist.Serialize(); err == nil {
				t.Errorf("Serialize() = %q, want an error", serialized)
			}
		})
	}
}
