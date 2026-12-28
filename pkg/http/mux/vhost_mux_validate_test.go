package mux

import (
	"net/http"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	muxErrors "github.com/altshiftab/utils_go/pkg/http/mux/errors"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
)

func TestVhostMux_Validate(t *testing.T) {
	t.Parallel()

	ungated := func() *Mux { return New(&endpointPkg.Endpoint{Method: http.MethodGet, Path: "/a"}) }

	testCases := []struct {
		name     string
		vhostMux *VhostMux
		// expected are the errors the result is, each of them; none means the vhosts are accepted.
		expected []error
		// expectedText is what the message names, so that the host at fault can be found.
		expectedText []string
		// expectedCount is how many errors were joined.
		expectedCount int
	}{
		{
			name:     "no vhost mux",
			expected: []error{nil_error.New("vhost mux")},
		},
		{
			name:     "no map of hosts",
			vhostMux: &VhostMux{},
			expected: []error{nil_error.New("host to mux specification")},
		},
		{
			name:     "no hosts",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{}},
		},
		{
			name: "a mux to serve, a redirect, and a handler that cannot say what it is",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": {Mux: New(gated(http.MethodGet, "/a"), open(http.MethodGet, "/b"))},
				"b.example": {RedirectTo: "https://a.example"},
				"c.example": {Mux: http.NotFoundHandler()},
			}},
		},
		{
			name: "a host with no specification",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": nil,
			}},
			expected:      []error{nil_error.New("mux specification")},
			expectedText:  []string{`"a.example"`},
			expectedCount: 1,
		},
		{
			name: "a specification with neither a mux nor a redirect",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": {},
			}},
			expected:      []error{muxErrors.ErrUnusableMuxSpecification},
			expectedText:  []string{`"a.example"`},
			expectedCount: 1,
		},
		{
			name: "a specification whose mux is a nil pointer",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": {Mux: (*Mux)(nil)},
			}},
			expected:      []error{muxErrors.ErrUnusableMuxSpecification},
			expectedText:  []string{`"a.example"`},
			expectedCount: 1,
		},
		{
			name: "a specification whose mux is a nil function",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": {Mux: http.HandlerFunc(nil)},
			}},
			expected:      []error{muxErrors.ErrUnusableMuxSpecification},
			expectedText:  []string{`"a.example"`},
			expectedCount: 1,
		},
		{
			name: "a mux with an endpoint nothing requires a credential of",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": {Mux: New(gated(http.MethodGet, "/a"))},
				"b.example": {Mux: ungated()},
			}},
			expected:      []error{muxErrors.ErrEndpointWithoutAuthentication},
			expectedText:  []string{`"b.example"`, "GET /a"},
			expectedCount: 1,
		},
		{
			name: "a redirect is not asked about its mux",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"a.example": {RedirectTo: "https://b.example", Mux: ungated()},
			}},
		},
		{
			name: "every host at fault, in the order of their names",
			vhostMux: &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{
				"c.example": {Mux: ungated()},
				"a.example": {},
				"b.example": nil,
			}},
			expected: []error{
				muxErrors.ErrUnusableMuxSpecification,
				nil_error.New("mux specification"),
				muxErrors.ErrEndpointWithoutAuthentication,
			},
			expectedText:  []string{`"a.example"`, `"b.example"`, `"c.example"`},
			expectedCount: 3,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := testCase.vhostMux.Validate()

			if len(testCase.expected) == 0 {
				if err != nil {
					t.Fatalf("validate: got %v, want no error", err)
				}
				return
			}
			if err == nil {
				t.Fatal("validate: got no error, want one")
			}

			for _, expected := range testCase.expected {
				if !isOrEquals(err, expected) {
					t.Errorf("validate: got %v, want it to be %v", err, expected)
				}
			}

			position := 0
			for _, text := range testCase.expectedText {
				index := strings.Index(err.Error()[position:], text)
				if index < 0 {
					t.Errorf("validate: got %q, want it to name %s after what came before it", err, text)
					continue
				}
				position += index
			}

			if testCase.expectedCount == 0 {
				return
			}
			joined, ok := err.(interface{ Unwrap() []error })
			if !ok {
				t.Fatalf("validate: got %T, want joined errors", err)
			}
			if count := len(joined.Unwrap()); count != testCase.expectedCount {
				t.Errorf("validate: got %d errors, want %d: %v", count, testCase.expectedCount, err)
			}
		})
	}
}
