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
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"answer":"` + sentinel + `"}`))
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
		// wantLogged is what the line has to say, whatever it leaves out.
		wantLogged []string
		wantErr    bool
	}{
		{name: "public", url: server.URL, wantLogged: []string{`"status_code":200`, `"/search"`}},
		{name: "private", url: server.URL, private: true, wantLogged: []string{`"status_code":200`, `"/search"`}},
		{name: "public, failed", url: closedUrl, wantLogged: []string{"connection refused"}, wantErr: true},
		{name: "private, failed", url: closedUrl, private: true, wantLogged: []string{"connection refused"}, wantErr: true},
	}
	for _, testCase := range testCases {
		var buffer bytes.Buffer
		slog.SetDefault(http_logger.New(
			http_logger_config.WithWriter(&buffer),
			http_logger_config.WithLogLevel(slog.LevelDebug),
			http_logger_config.WithHttpContextExtractor(http_context_extractor.New()),
		).Logger)

		_, _, err := altshiftHttpUtils.Fetch(
			context.Background(),
			testCase.url+"/search?q="+sentinel,
			fetch_config.WithMethod(http.MethodPost),
			fetch_config.WithBody([]byte(`{"question":"`+sentinel+`"}`)),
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
		// Public, the sentinel is written in the bodies or the URL, so the private case can see it at
		// all.
		if written := strings.Contains(line, sentinel); written == testCase.private {
			t.Errorf("%s: the sentinel is written: %t: %s", testCase.name, written, line)
		}
	}
}
