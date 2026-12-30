package utils_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	altshiftContext "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor"
	altshiftHttpUtils "github.com/altshiftab/utils_go/pkg/http/utils"
	"github.com/altshiftab/utils_go/pkg/log/http_logger"
	"github.com/altshiftab/utils_go/pkg/log/http_logger/http_logger_config"
)

// sentinel stands for what a private exchange carries: a mail's subject, a search, a secret.
const sentinel = "SENTINEL-PRIVATE-7f3c"

// logged is what the error is written as by a logger that masks nothing, so that only the private option keeps the
// sentinel out of it.
func logged(t *testing.T, err error) string {
	t.Helper()

	var buffer bytes.Buffer
	logger := http_logger.New(
		http_logger_config.WithWriter(&buffer),
		http_logger_config.WithHttpContextExtractor(http_context_extractor.New()),
	)
	logger.ErrorContext(altshiftContext.WithError(context.Background(), err), "The fetch failed.")
	return buffer.String()
}

// refusalBody is the body of the refusal an error carries in its HTTP context, as a client reads it to tell one
// refusal from another.
func refusalBody(err error) string {
	contextError, ok := errors.AsType[altshiftErrors.ContextErrorI](err)
	if !ok || contextError == nil {
		return ""
	}
	errorContext := contextError.GetContext()
	if errorContext == nil || *errorContext == nil {
		return ""
	}
	httpContext, ok := (*errorContext).Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext)
	if !ok || httpContext == nil {
		return ""
	}
	return string(httpContext.ResponseBody)
}

func TestFetch_Private(t *testing.T) {
	t.Parallel()

	serve := func(status int, body string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(status)
			_, _ = writer.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return server
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closedUrl := closed.URL
	closed.Close()

	type number struct {
		N int `json:"n"`
	}
	type moment struct {
		T time.Time `json:"t"`
	}
	type unencodable struct {
		S string   `json:"s"`
		C chan int `json:"c"`
	}

	testCases := []struct {
		name  string
		fetch func(ctx context.Context, private bool) error
		// refusal says the server refused, whose body the caller can still read from the error.
		refusal bool
	}{
		{
			name: "a value of the wrong type, which the decoder quotes",
			fetch: func(ctx context.Context, private bool) error {
				server := serve(http.StatusOK, `{"n":"`+sentinel+`"}`)
				_, _, err := altshiftHttpUtils.FetchJson[*number](ctx, server.URL, fetch_config.WithPrivate(private))
				return err
			},
		},
		{
			name: "a conversion that fails, whose error quotes the value",
			fetch: func(ctx context.Context, private bool) error {
				server := serve(http.StatusOK, `{"t":"`+sentinel+`"}`)
				_, _, err := altshiftHttpUtils.FetchJson[*moment](ctx, server.URL, fetch_config.WithPrivate(private))
				return err
			},
		},
		{
			name: "a body that is not JSON",
			fetch: func(ctx context.Context, private bool) error {
				server := serve(http.StatusOK, `{"n":"`+sentinel+`", x}`)
				_, _, err := altshiftHttpUtils.FetchJson[*number](ctx, server.URL, fetch_config.WithPrivate(private))
				return err
			},
		},
		{
			name: "a request that never reaches the server, with a query",
			fetch: func(ctx context.Context, private bool) error {
				_, _, err := altshiftHttpUtils.Fetch(ctx, closedUrl+"/search?q="+sentinel, fetch_config.WithPrivate(private))
				return err
			},
		},
		{
			name: "a refusal with a body, to a URL with a query",
			fetch: func(ctx context.Context, private bool) error {
				server := serve(http.StatusInternalServerError, `{"message":"`+sentinel+`"}`)
				_, _, err := altshiftHttpUtils.Fetch(ctx, server.URL+"/search?q="+sentinel, fetch_config.WithPrivate(private))
				return err
			},
			refusal: true,
		},
		{
			name: "a request body that cannot be encoded",
			fetch: func(ctx context.Context, private bool) error {
				server := serve(http.StatusOK, `{}`)
				_, _, err := altshiftHttpUtils.FetchJsonWithBody[*number](
					ctx, server.URL, &unencodable{S: sentinel}, fetch_config.WithPrivate(private),
				)
				return err
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()

			// Without the option the sentinel is written, so the case can see it at all.
			publicErr := testCase.fetch(ctx, false)
			if publicErr == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(publicErr.Error()+logged(t, publicErr), sentinel) {
				t.Fatal("the sentinel is not written even without the option, so the case proves nothing")
			}

			privateErr := testCase.fetch(ctx, true)
			if privateErr == nil {
				t.Fatal("no error when private")
			}
			if strings.Contains(privateErr.Error(), sentinel) {
				t.Errorf("the error's message carries the sentinel: %s", privateErr.Error())
			}
			if line := logged(t, privateErr); strings.Contains(line, sentinel) {
				t.Errorf("the logged error carries the sentinel: %s", line)
			}
			// A refusal's body is the API's account of it, kept for the caller; any other body is the content.
			if body := refusalBody(privateErr); strings.Contains(body, sentinel) != testCase.refusal {
				t.Errorf("the body readable from the error is %q", body)
			}
		})
	}
}

// A private exchange is written to the debug log as it is to an error: what was asked and answered,
// without the bodies or the query, and one that failed without the URL its error names.
//
//nolint:paralleltest // Replaces the default logger, which is global.
func TestFetch_PrivateDebugLog(t *testing.T) {
	// Each part of the exchange carries a sentinel of its own, so that a part that stops being
	// written is seen to.
	const (
		querySentinel    = sentinel + "-query"
		requestSentinel  = sentinel + "-request"
		responseSentinel = sentinel + "-response"
		locationSentinel = sentinel + "-location"
		uploadSentinel   = sentinel + "-upload"
	)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		// As Google's upload servers answer.
		writer.Header().Set("Location", "https://uploads.example.test/upload?upload_id="+locationSentinel)
		writer.Header().Set("X-GUploader-UploadID", uploadSentinel)
		if strings.HasPrefix(request.URL.Path, "/refused") {
			writer.WriteHeader(http.StatusForbidden)
		}
		_, _ = writer.Write([]byte(`{"answer":"` + responseSentinel + `"}`))
	}))
	t.Cleanup(server.Close)

	closed := httptest.NewServer(http.NotFoundHandler())
	closedUrl := closed.URL
	closed.Close()

	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	testCases := []struct {
		name    string
		url     string
		private bool
		// wantLogged is what the line has to say, whatever it leaves out; wantWritten the sentinels
		// a public exchange's line carries, so that the private case is seen to leave them out.
		wantLogged  []string
		wantWritten []string
		wantErr     bool
	}{
		{
			name:        "public",
			url:         server.URL + "/search",
			wantLogged:  []string{`"status_code":200`, `"/search"`},
			wantWritten: []string{querySentinel, requestSentinel, responseSentinel, locationSentinel, uploadSentinel},
		},
		{name: "private", url: server.URL + "/search", private: true, wantLogged: []string{`"status_code":200`, `"/search"`, `Location: https://uploads.example.test/upload\r\n`}},
		{
			name:        "public, refused",
			url:         server.URL + "/refused",
			wantLogged:  []string{`"status_code":403`, `"/refused"`},
			wantWritten: []string{querySentinel, requestSentinel, responseSentinel, locationSentinel, uploadSentinel},
			wantErr:     true,
		},
		{name: "private, refused", url: server.URL + "/refused", private: true, wantLogged: []string{`"status_code":403`, `"/refused"`}, wantErr: true},
		{
			name:        "public, failed",
			url:         closedUrl + "/search",
			wantLogged:  []string{"connection refused"},
			wantWritten: []string{querySentinel},
			wantErr:     true,
		},
		{name: "private, failed", url: closedUrl + "/search", private: true, wantLogged: []string{"connection refused"}, wantErr: true},
	}
	// Not parallel: each case replaces the default logger.
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var buffer bytes.Buffer
			slog.SetDefault(http_logger.New(
				http_logger_config.WithWriter(&buffer),
				http_logger_config.WithLogLevel(slog.LevelDebug),
				http_logger_config.WithHttpContextExtractor(http_context_extractor.New()),
			).Logger)

			_, _, err := altshiftHttpUtils.Fetch(
				context.Background(),
				testCase.url+"?q="+querySentinel,
				fetch_config.WithMethod(http.MethodPost),
				fetch_config.WithBody([]byte(`{"question":"`+requestSentinel+`"}`)),
				fetch_config.WithPrivate(testCase.private),
			)
			if (err != nil) != testCase.wantErr {
				t.Fatalf("%s: fetch: %v", testCase.name, err)
			}

			line := buffer.String()
			if !strings.Contains(line, altshiftHttpUtils.FetchPerformedMessage) {
				t.Errorf("%s: the fetch is not logged as performed: %s", testCase.name, line)
			}
			for _, want := range testCase.wantLogged {
				if !strings.Contains(line, want) {
					t.Errorf("%s: %q is not logged: %s", testCase.name, want, line)
				}
			}
			for _, want := range testCase.wantWritten {
				if !strings.Contains(line, want) {
					t.Errorf("%s: %q is not written, so the private case proves nothing of it: %s", testCase.name, want, line)
				}
			}
			if testCase.private && strings.Contains(line, sentinel) {
				t.Errorf("%s: the line carries a sentinel: %s", testCase.name, line)
			}
		})
	}
}
