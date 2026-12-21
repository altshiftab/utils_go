package mux

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	muxErrors "github.com/altshiftab/utils_go/pkg/http/mux/errors"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
)

func gated(method string, path string) *endpointPkg.Endpoint {
	return &endpointPkg.Endpoint{Method: method, Path: path, AuthenticationParser: anyAuthenticationParser()}
}

func open(method string, path string) *endpointPkg.Endpoint {
	return &endpointPkg.Endpoint{Method: method, Path: path, Public: true}
}

func TestMux_Validate(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		// build makes the mux as a service would, by the calls it makes before it serves.
		build func() *Mux
		// expected are the errors the result is, each of them; none means the mux is accepted.
		expected []error
		// expectedText is what the message names, so that the endpoint at fault can be found.
		expectedText []string
		// expectedCount is how many errors were joined.
		expectedCount int
	}{
		{
			name:  "no endpoints",
			build: func() *Mux { return &Mux{} },
		},
		{
			name: "gated and public endpoints that say what they are",
			build: func() *Mux {
				return New(gated(http.MethodGet, "/a"), open(http.MethodGet, "/b"), gated(http.MethodPost, "/a"))
			},
		},
		{
			name: "not public and nothing requires a credential",
			build: func() *Mux {
				return New(gated(http.MethodGet, "/a"), &endpointPkg.Endpoint{Method: http.MethodPost, Path: "/a"})
			},
			expected:      []error{muxErrors.ErrEndpointWithoutAuthentication, muxErrors.ErrUnusableMuxSpecification},
			expectedText:  []string{"POST /a"},
			expectedCount: 1,
		},
		{
			name: "public and a parser requires a credential",
			build: func() *Mux {
				endpoint := gated(http.MethodGet, "/a")
				endpoint.Public = true
				return New(endpoint)
			},
			expected:      []error{muxErrors.ErrPublicEndpointWithAuthentication},
			expectedText:  []string{"GET /a"},
			expectedCount: 1,
		},
		{
			name: "the parser taken away after the endpoint was added",
			build: func() *Mux {
				endpoint := gated(http.MethodGet, "/a")
				mux := New(endpoint)
				endpoint.AuthenticationParser = nil
				return mux
			},
			expected:      []error{muxErrors.ErrEndpointWithoutAuthentication},
			expectedText:  []string{"GET /a"},
			expectedCount: 1,
		},
		{
			name: "the parser set after the endpoint was added",
			build: func() *Mux {
				endpoint := &endpointPkg.Endpoint{Method: http.MethodGet, Path: "/a"}
				mux := New(endpoint)
				endpoint.AuthenticationParser = anyAuthenticationParser()
				return mux
			},
		},
		{
			name:          "no method",
			build:         func() *Mux { return New(open("", "/a")) },
			expected:      []error{empty_error.New("endpoint method")},
			expectedText:  []string{`"/a"`},
			expectedCount: 1,
		},
		{
			name:          "no path",
			build:         func() *Mux { return New(open(http.MethodGet, "")) },
			expected:      []error{empty_error.New("endpoint path")},
			expectedText:  []string{`"GET"`},
			expectedCount: 1,
		},
		{
			name:          "a nil endpoint given to Add",
			build:         func() *Mux { return New(open(http.MethodGet, "/a"), nil, nil) },
			expected:      []error{nil_error.New("endpoint")},
			expectedText:  []string{"2 times"},
			expectedCount: 1,
		},
		{
			name: "a nil endpoint written to the map",
			build: func() *Mux {
				return &Mux{EndpointMap: map[string]map[string]*endpointPkg.Endpoint{"/a": {http.MethodGet: nil}}}
			},
			expected:      []error{nil_error.New("endpoint")},
			expectedText:  []string{"GET /a"},
			expectedCount: 1,
		},
		{
			name: "a gated endpoint replaced by a public one",
			build: func() *Mux {
				mux := New(gated(http.MethodGet, "/a"))
				mux.Add(open("get", "/a"))
				return mux
			},
			expected:      []error{muxErrors.ErrEndpointReplaced, muxErrors.ErrUnusableMuxSpecification},
			expectedText:  []string{"GET /a"},
			expectedCount: 1,
		},
		{
			name: "the same endpoint added twice",
			build: func() *Mux {
				endpoint := gated(http.MethodGet, "/a")
				return New(endpoint, endpoint)
			},
		},
		{
			name: "an endpoint deleted and then added anew",
			build: func() *Mux {
				first := gated(http.MethodGet, "/a")
				mux := New(first)
				mux.Delete(first)
				mux.Add(gated(http.MethodGet, "/a"))
				return mux
			},
		},
		{
			name: "a replaced endpoint deleted, and one added after it",
			build: func() *Mux {
				mux := New(gated(http.MethodGet, "/a"))
				replacement := gated(http.MethodGet, "/a")
				mux.Add(replacement)
				mux.Delete(replacement)
				mux.Add(gated(http.MethodGet, "/a"))
				return mux
			},
		},
		{
			name: "everything wrong at once is all reported",
			build: func() *Mux {
				mux := New(
					nil,
					gated(http.MethodGet, "/replaced"),
					&endpointPkg.Endpoint{Method: http.MethodGet, Path: "/b"},
					&endpointPkg.Endpoint{Method: http.MethodDelete, Path: "/a"},
				)
				mux.Add(gated(http.MethodGet, "/replaced"))
				return mux
			},
			expected: []error{
				nil_error.New("endpoint"),
				muxErrors.ErrEndpointReplaced,
				muxErrors.ErrEndpointWithoutAuthentication,
			},
			expectedText:  []string{"GET /replaced", "DELETE /a", "GET /b"},
			expectedCount: 4,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := testCase.build().Validate()

			if len(testCase.expected) == 0 {
				if err != nil {
					t.Fatalf("got %v, expected no error", err)
				}
				return
			}
			if err == nil {
				t.Fatal("got no error")
			}

			for _, expected := range testCase.expected {
				if !isOrEquals(err, expected) {
					t.Errorf("got %v, expected it to be %v", err, expected)
				}
			}
			for _, text := range testCase.expectedText {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("got %q, expected it to name %q", err.Error(), text)
				}
			}

			joined, ok := err.(interface{ Unwrap() []error })
			if !ok {
				t.Fatalf("got a %T, expected joined errors", err)
			}
			if count := len(joined.Unwrap()); count != testCase.expectedCount {
				t.Errorf("got %d errors, expected %d: %v", count, testCase.expectedCount, err)
			}
		})
	}
}

// isOrEquals is errors.Is for the sentinels, and a match by message for the nil and empty errors,
// which are made anew wherever one is returned and so are never the same value twice.
func isOrEquals(err error, target error) bool {
	if errors.Is(err, target) {
		return true
	}

	if nilError, ok := errors.AsType[*nil_error.Error](err); ok && nilError.Error() == target.Error() {
		return true
	}
	if emptyError, ok := errors.AsType[*empty_error.Error](err); ok && emptyError.Error() == target.Error() {
		return true
	}

	return false
}

// The order is the paths', then the methods', whatever order the map gives them in: a service
// refused at startup says the same thing each time it is started.
func TestMux_Validate_Order(t *testing.T) {
	t.Parallel()

	mux := New(
		&endpointPkg.Endpoint{Method: http.MethodPost, Path: "/b"},
		&endpointPkg.Endpoint{Method: http.MethodGet, Path: "/b"},
		&endpointPkg.Endpoint{Method: http.MethodGet, Path: "/a"},
	)

	const expected = "unusable mux specification: non-public endpoint without authentication parser: GET /a\n" +
		"unusable mux specification: non-public endpoint without authentication parser: GET /b\n" +
		"unusable mux specification: non-public endpoint without authentication parser: POST /b"

	for range 20 {
		err := mux.Validate()
		if err == nil {
			t.Fatal("got no error")
		}
		if err.Error() != expected {
			t.Fatalf("got %q, expected %q", err.Error(), expected)
		}
	}
}

func TestMux_Validate_NilMux(t *testing.T) {
	t.Parallel()

	var mux *Mux
	if err := mux.Validate(); !isOrEquals(err, nil_error.New("mux")) {
		t.Errorf("got %v, expected a nil mux error", err)
	}
}
