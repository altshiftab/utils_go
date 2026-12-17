package service

import (
	"bytes"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/service/service_config"
	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor/http_context_extractor_config"
	altshiftHttpLogger "github.com/altshiftab/utils_go/pkg/log/http_logger"
	"github.com/altshiftab/utils_go/pkg/log/http_logger/http_logger_config"
	"github.com/altshiftab/utils_go/pkg/schema"
)

// The credential a page carries in its address, which the reports about that page name.
const reportingTestToken = "zhhjetavkELn1GOhywaXHdOatMAmhMro6ksgHu2XP7o" //nolint:gosec // G101: a stand-in, not a token.

// What the address of a connection carries in its path, which a report of the connection names.
const reportingTestPathSecret = "kq3VnT8sXw2LpRz9" //nolint:gosec // G101: a stand-in, not a secret.

// What the address of a connection carries in its query, which no service names beforehand.
const reportingTestQuerySecret = "Zp4wQx7LmN2vBt9K" //nolint:gosec // G101: a stand-in, not a secret.

const reportedPageUrl = "https://example.com/verification?token=" + reportingTestToken

// A report says what a browser blocked on a page, and names that page by its full address. Where
// the address is the credential, the report carries the credential -- into the entry the violation
// is logged under, into the access line for the request that delivered it, and into the raw body
// recorded alongside both.
//
// One declaration of what is secret covers all of them. Remove the MaskedUrlParams entry below and
// this fails.
//
//nolint:paralleltest // Replaces the default logger, which is global.
func TestReportedUrlsAreMasked(t *testing.T) {
	testCases := []struct {
		name        string
		path        string
		contentType string
		body        string
	}{
		{
			name:        "the reporting api endpoint",
			path:        CspReportToPath,
			contentType: "application/reports+json",
			body: `[{"age":44274,"type":"csp-violation","url":"` + reportedPageUrl + `",` +
				`"user_agent":"ua","body":{"documentURL":"` + reportedPageUrl + `",` +
				`"referrer":"` + reportedPageUrl + `","blockedURL":"trusted-types-policy",` +
				`"effectiveDirective":"trusted-types","originalPolicy":"trusted-types lit-html",` +
				`"disposition":"enforce","statusCode":200}}]`,
		},
		{
			name:        "the deprecated report-uri endpoint",
			path:        CspReportUriPath,
			contentType: "application/csp-report",
			body: `{"csp-report":{"document-uri":"` + reportedPageUrl + `",` +
				`"referrer":"` + reportedPageUrl + `","violated-directive":"script-src",` +
				`"effective-directive":"script-src","original-policy":"script-src 'self'",` +
				`"blocked-uri":"inline","disposition":"enforce","status-code":200}}`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// What a service declares: the page whose query is a credential, and the report
			// endpoints whose bodies are recorded verbatim. The first covers every URL the entry
			// carries -- the Referer, and each URL the parsed report names. The second is needed
			// besides it because a body is opaque bytes rather than a URL, and is kept as sent.
			extractor := http_context_extractor.New(
				http_context_extractor_config.WithMaskedUrlParams(
					&schema.Url{Path: "/verification", Query: "token"},
				),
				http_context_extractor_config.WithMaskedRequestBodyUrls(
					&schema.Url{Path: CspReportToPath},
					&schema.Url{Path: CspReportUriPath},
				),
			)

			var buffer bytes.Buffer
			logger := altshiftHttpLogger.New(
				http_logger_config.WithLogLevel(slog.LevelDebug),
				http_logger_config.WithHttpContextExtractor(extractor),
				http_logger_config.WithWriter(&buffer),
			)

			previous := slog.Default()
			slog.SetDefault(logger.Logger)
			t.Cleanup(func() { slog.SetDefault(previous) })

			service, err := New(
				service_config.WithEndpoints(noContentEndpoint()),
				service_config.WithReporting(true),
			)
			if err != nil {
				t.Fatalf("new: %v", err)
			}

			address := serveListener(t, service)

			request, err := http.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				"http://"+address+testCase.path,
				strings.NewReader(testCase.body),
			)
			if err != nil {
				t.Fatalf("http new request with context: %v", err)
			}
			request.Header.Set("Content-Type", testCase.contentType)
			// The page hands its address to everything it asks for, this report included.
			request.Header.Set("Referer", reportedPageUrl)

			response, err := (&http.Client{}).Do(request)
			if err != nil {
				t.Fatalf("client do: %v", err)
			}
			defer func() { _ = response.Body.Close() }()

			if response.StatusCode >= http.StatusBadRequest {
				t.Fatalf("the report was refused with %d", response.StatusCode)
			}

			logged := buffer.String()
			if logged == "" {
				t.Fatal("expected the logger to have written something to check")
			}

			if strings.Contains(logged, reportingTestToken) {
				t.Errorf("the token reached the log: %s", logged)
			}

			// The page the report is about has to survive, or the report says nothing.
			if !strings.Contains(logged, "/verification") {
				t.Errorf("the reported page was lost from the log: %s", logged)
			}
		})
	}
}

// A connection allowlist violation is logged as what the browser said of it: which connection, of
// which page, against which allowlist. The page is named by its full address, as in every report,
// so what masks the others masks this one.
//
//nolint:paralleltest // Replaces the default logger, which is global.
func TestConnectionAllowlistViolationIsLogged(t *testing.T) {
	extractor := http_context_extractor.New(
		http_context_extractor_config.WithMaskedUrlParams(
			&schema.Url{Path: "/verification", Query: "token"},
		),
		// A secret in a path, which the mask finds only in a path that ends where the secret does.
		http_context_extractor_config.WithMaskedUrlPaths(
			&http_context_extractor_config.MaskedUrlPath{Pattern: regexp.MustCompile(`^/collect/([A-Za-z0-9_-]+)$`)},
		),
		http_context_extractor_config.WithMaskedRequestBodyUrls(
			&schema.Url{Path: ConnectionAllowlistPath},
		),
	)

	var buffer bytes.Buffer
	logger := altshiftHttpLogger.New(
		http_logger_config.WithLogLevel(slog.LevelDebug),
		http_logger_config.WithHttpContextExtractor(extractor),
		http_logger_config.WithWriter(&buffer),
	)

	previous := slog.Default()
	slog.SetDefault(logger.Logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	service, err := New(
		service_config.WithEndpoints(noContentEndpoint()),
		service_config.WithReporting(true),
		service_config.WithConnectionAllowlist(&connection_allowlist.ConnectionAllowlist{ResponseOrigin: true}, true),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	address := serveListener(t, service)

	// What Chromium's ConnectionAllowlistViolationReportBody writes.
	body := `[{"age":12,"type":"connection-allowlist","url":"` + reportedPageUrl + `",` +
		`"user_agent":"ua","body":{"url":"` + reportedPageUrl + `",` +
		`"connection":"https://other.example/collect/` + reportingTestPathSecret + `?code=` + reportingTestQuerySecret + `#state",` +
		`"allowlist":["https://example.com"],` +
		`"disposition":"enforce"}}]`

	request, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"http://"+address+ConnectionAllowlistPath,
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatalf("http new request with context: %v", err)
	}
	request.Header.Set("Content-Type", "application/reports+json")

	response, err := (&http.Client{}).Do(request)
	if err != nil {
		t.Fatalf("client do: %v", err)
	}
	if response == nil {
		t.Fatal("nil response")
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode >= http.StatusBadRequest {
		t.Fatalf("the report was refused with %d", response.StatusCode)
	}

	logged := buffer.String()

	for _, expected := range []string{
		"A connection to https://other.example/collect/",
		" was blocked by the page's connection allowlist.",
		`"connection_allowlist_violations":[{`,
		`"connection":"https://other.example/collect/`,
		`"allowlist":["https://example.com"]`,
		`"disposition":"enforce"`,
		"log_connection_allowlist_violations",
		"/verification",
	} {
		if !strings.Contains(logged, expected) {
			t.Errorf("the log lacks %q: %s", expected, logged)
		}
	}

	if strings.Contains(logged, reportingTestToken) {
		t.Errorf("the token reached the log: %s", logged)
	}

	// The connection is named twice, in the report and in the message written from it, and what
	// its path carries is for neither.
	if strings.Contains(logged, reportingTestPathSecret) {
		t.Errorf("the secret in the connection's path reached the log: %s", logged)
	}

	// The query of a connection is dropped whatever the service declared: nothing here names it. The
	// body the report arrived in is kept from the log by the service saying so, as it says here.
	if strings.Contains(logged, reportingTestQuerySecret) {
		t.Errorf("the secret in the connection's query reached the log: %s", logged)
	}
}

func TestWithoutQuery(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		address  string
		expected string
	}{
		{name: "nothing to drop", address: "https://other.example/collect", expected: "https://other.example/collect"},
		{name: "a query", address: "https://other.example/collect?code=abc", expected: "https://other.example/collect"},
		{name: "a fragment", address: "https://other.example/collect#state", expected: "https://other.example/collect"},
		{name: "a query and a fragment", address: "https://other.example/?a=b#c?d", expected: "https://other.example/"},
		{name: "an empty query", address: "https://other.example/collect?", expected: "https://other.example/collect"},
		{name: "what is no address", address: "webrtc", expected: "webrtc"},
		{name: "nothing", address: "", expected: ""},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := withoutQuery(testCase.address); got != testCase.expected {
				t.Errorf("got %q, want %q", got, testCase.expected)
			}
		})
	}
}

// Chromium 158 names the connection and the disposition in the body and nothing else, the page
// being named by the report the body is in. The endpoint refused that with a 422 until the body's
// other members were asked of no report, so that nothing a browser of that version reported was
// logged at all.
//
//nolint:paralleltest // Replaces the default logger, which is global.
func TestConnectionAllowlistViolationAsChromium158SendsIt(t *testing.T) {
	var buffer bytes.Buffer
	logger := altshiftHttpLogger.New(
		http_logger_config.WithLogLevel(slog.LevelDebug),
		http_logger_config.WithWriter(&buffer),
	)

	previous := slog.Default()
	slog.SetDefault(logger.Logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	service, err := New(
		service_config.WithEndpoints(noContentEndpoint()),
		service_config.WithReporting(true),
		service_config.WithConnectionAllowlist(&connection_allowlist.ConnectionAllowlist{ResponseOrigin: true}, false),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	address := serveListener(t, service)

	// As it was posted for a frame the page's allowlist did not name, the hosts aside.
	body := `[{"age":1,"body":{"connection":"https://other.example/frame?f=1","disposition":"report"},` +
		`"type":"connection-allowlist","url":"https://example.com/page","user_agent":"ua"}]`

	request, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"http://"+address+ConnectionAllowlistPath,
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatalf("http new request with context: %v", err)
	}
	request.Header.Set("Content-Type", "application/reports+json")

	response, err := (&http.Client{}).Do(request)
	if err != nil {
		t.Fatalf("client do: %v", err)
	}
	if response == nil {
		t.Fatal("nil response")
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode >= http.StatusBadRequest {
		t.Fatalf("the report was refused with %d", response.StatusCode)
	}

	logged := buffer.String()
	for _, expected := range []string{
		"A connection to https://other.example/frame would have been blocked by the page's connection allowlist.",
		`"connection":"https://other.example/frame"`,
		`"disposition":"report"`,
		`"url":"https://example.com/page"`,
		"log_connection_allowlist_violations",
	} {
		if !strings.Contains(logged, expected) {
			t.Errorf("the log lacks %q: %s", expected, logged)
		}
	}
}
