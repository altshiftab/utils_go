package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	altshiftMux "github.com/altshiftab/utils_go/pkg/http/mux"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	"github.com/altshiftab/utils_go/pkg/http/service/service_config"
	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	cspUtils "github.com/altshiftab/utils_go/pkg/http/utils/content_security_policy"
)

func TestSetConnectionAllowlist(t *testing.T) {
	t.Parallel()

	replacement := &connection_allowlist.ConnectionAllowlist{
		ResponseOrigin: true,
		Patterns:       []string{"https://login.example"},
		ReportTo:       "elsewhere",
	}

	testCases := []struct {
		name      string
		enforced  bool
		reporting bool
		// expectedHeader is the header the replacement is said in, and expectedValue what it says.
		expectedHeader string
		expectedValue  string
	}{
		{
			name:           "reported only, to the service's endpoint",
			reporting:      true,
			expectedHeader: connection_allowlist.ReportOnlyHeaderName,
			expectedValue:  `(response-origin "https://login.example");report-to=connection-allowlist-endpoint`,
		},
		{
			name:           "enforced, and reported to the service's endpoint",
			enforced:       true,
			reporting:      true,
			expectedHeader: connection_allowlist.HeaderName,
			expectedValue:  `(response-origin "https://login.example");report-to=connection-allowlist-endpoint`,
		},
		{
			// The service declares no endpoint, so the one the allowlist names is all there is.
			name:           "enforced by a service that collects nothing",
			enforced:       true,
			expectedHeader: connection_allowlist.HeaderName,
			expectedValue:  `(response-origin "https://login.example");report-to=elsewhere`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service, err := New(
				service_config.WithHost("example.com"),
				service_config.WithReporting(testCase.reporting),
				service_config.WithConnectionAllowlist(&connection_allowlist.ConnectionAllowlist{ResponseOrigin: true}, testCase.enforced),
			)
			if err != nil {
				t.Fatalf("new: %v", err)
			}

			given := *replacement
			if err := SetConnectionAllowlist(service.Mux, &given); err != nil {
				t.Fatalf("set connection allowlist: %v", err)
			}

			headers := service.Mux.DefaultDocumentHeaders
			for _, headerName := range []string{connection_allowlist.HeaderName, connection_allowlist.ReportOnlyHeaderName} {
				value, ok := headers[headerName]
				if headerName != testCase.expectedHeader {
					if ok {
						t.Errorf("%s is said: %q", headerName, value)
					}

					continue
				}
				if value != testCase.expectedValue {
					t.Errorf("%s = %q, want %q", headerName, value, testCase.expectedValue)
				}
			}

			if given.ReportTo != replacement.ReportTo {
				t.Errorf("the allowlist given was changed: report-to is %q", given.ReportTo)
			}

			// The header for one document is said the same way.
			header, err := ConnectionAllowlistHeader(service.Mux, &connection_allowlist.ConnectionAllowlist{})
			if err != nil {
				t.Fatalf("connection allowlist header: %v", err)
			}
			if header == nil {
				t.Fatal("nil header")
			}
			if header.Name != testCase.expectedHeader || !header.Overwrite {
				t.Errorf("header %q, overwrite %t; want %q overwriting", header.Name, header.Overwrite, testCase.expectedHeader)
			}
		})
	}
}

func TestSetConnectionAllowlistRefusals(t *testing.T) {
	t.Parallel()

	withAllowlist, err := New(
		service_config.WithHost("example.com"),
		service_config.WithConnectionAllowlist(&connection_allowlist.ConnectionAllowlist{ResponseOrigin: true}, false),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	withoutAllowlist, err := New(service_config.WithHost("example.com"))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	testCases := []struct {
		name      string
		mux       *altshiftMux.Mux
		allowlist *connection_allowlist.ConnectionAllowlist
		// expected is the error it is refused with, where the refusal is one a caller can tell apart.
		expected error
	}{
		{name: "no mux", allowlist: &connection_allowlist.ConnectionAllowlist{}},
		{name: "no allowlist", mux: withAllowlist.Mux},
		{
			name:      "a service made without an allowlist",
			mux:       withoutAllowlist.Mux,
			allowlist: &connection_allowlist.ConnectionAllowlist{},
			expected:  ErrNoConnectionAllowlist,
		},
		{
			name:      "an allowlist the header cannot carry",
			mux:       withAllowlist.Mux,
			allowlist: &connection_allowlist.ConnectionAllowlist{Patterns: []string{"https://cdn.example\r\nSet-Cookie: a=b"}},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := SetConnectionAllowlist(testCase.mux, testCase.allowlist)
			if err == nil {
				t.Fatal("expected an error")
			}
			if testCase.expected != nil && !errors.Is(err, testCase.expected) {
				t.Errorf("got %v, want %v", err, testCase.expected)
			}

			if header, err := ConnectionAllowlistHeader(testCase.mux, testCase.allowlist); err == nil {
				t.Errorf("expected an error for the header too, got %+v", header)
			}
		})
	}

	// A refusal leaves what the service said as it was.
	if value := withAllowlist.Mux.DefaultDocumentHeaders[connection_allowlist.ReportOnlyHeaderName]; value != "(response-origin)" {
		t.Errorf("the allowlist was changed by a refusal: %q", value)
	}
}

// A document under a policy of its own is served with the allowlist that policy gives it, and the
// service's other documents with the service's -- each once, in the one header.
func TestConnectionAllowlistOfOneDocument(t *testing.T) {
	t.Parallel()

	const ownPath = "/own"

	own := staticContentEndpoint(ownPath, "text/html")
	service, err := New(
		service_config.WithHost("example.com"),
		service_config.WithReporting(true),
		service_config.WithEndpoints(staticContentEndpoint("/", "text/html"), own),
		service_config.WithConnectionAllowlist(&connection_allowlist.ConnectionAllowlist{ResponseOrigin: true}, false),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	policy, err := service.Mux.GetContentSecurityPolicy()
	if err != nil {
		t.Fatalf("get content security policy: %v", err)
	}
	cspUtils.PatchCspFrameSrcWithHostSrc(policy, &url.URL{Scheme: "https", Host: "sign.example"})

	header, err := ConnectionAllowlistHeader(service.Mux, cspUtils.ConnectionAllowlist(policy))
	if err != nil {
		t.Fatalf("connection allowlist header: %v", err)
	}
	own.Handler = func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
		return &muxResponse.Response{Headers: []*muxResponse.HeaderEntry{header}}, nil
	}

	testCases := []struct {
		name     string
		path     string
		expected string
	}{
		{
			name:     "the service's allowlist",
			path:     "/",
			expected: `(response-origin);report-to=connection-allowlist-endpoint`,
		},
		{
			name:     "the document's own",
			path:     ownPath,
			expected: `(response-origin "https://sign.example");report-to=connection-allowlist-endpoint`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com"+testCase.path, nil)
			recorder := httptest.NewRecorder()
			service.Mux.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status %d", recorder.Code)
			}

			values := recorder.Header().Values(connection_allowlist.ReportOnlyHeaderName)
			if len(values) != 1 || values[0] != testCase.expected {
				t.Errorf("%s = %q, want %q once", connection_allowlist.ReportOnlyHeaderName, values, testCase.expected)
			}
			if values := recorder.Header().Values(connection_allowlist.HeaderName); len(values) != 0 {
				t.Errorf("%s is said: %q", connection_allowlist.HeaderName, values)
			}
		})
	}
}
