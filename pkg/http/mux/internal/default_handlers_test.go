package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	muxTypesResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	responseWriterPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/response_writer"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/problem_detail"
)

var errServerFailure = errors.New("server failure")

func newResponseWriter(recorder *httptest.ResponseRecorder) *responseWriterPkg.ResponseWriter {
	return &responseWriterPkg.ResponseWriter{ResponseWriter: recorder}
}

func TestDefaultResponseErrorHandler(t *testing.T) {
	t.Parallel()

	t.Run("nil response error is a no-op", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		DefaultResponseErrorHandler(t.Context(), nil, newResponseWriter(recorder))
		if recorder.Code != http.StatusOK || recorder.Body.Len() != 0 {
			t.Fatalf("expected no write, got code %d body %q", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("nil response writer does not panic", func(t *testing.T) {
		t.Parallel()
		DefaultResponseErrorHandler(t.Context(), &muxTypesResponseError.ResponseError{ServerError: errServerFailure}, nil)
	})

	t.Run("client error writes its status", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		DefaultResponseErrorHandler(
			t.Context(),
			&muxTypesResponseError.ResponseError{ProblemDetail: problem_detail.New(http.StatusBadRequest)},
			newResponseWriter(recorder),
		)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", recorder.Code)
		}
		if recorder.Body.Len() == 0 {
			t.Error("expected a problem detail body")
		}
	})

	t.Run("server error defaults to 500", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		DefaultResponseErrorHandler(
			t.Context(),
			&muxTypesResponseError.ResponseError{ServerError: errServerFailure},
			newResponseWriter(recorder),
		)
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", recorder.Code)
		}
	})

	t.Run("invalid response error writes nothing", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		DefaultResponseErrorHandler(t.Context(), &muxTypesResponseError.ResponseError{}, newResponseWriter(recorder))
		if recorder.Code != http.StatusOK || recorder.Body.Len() != 0 {
			t.Fatalf("expected no write, got code %d", recorder.Code)
		}
	})

	t.Run("already-written header is left untouched", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		writer := newResponseWriter(recorder)
		writer.WriteHeader(http.StatusTeapot)
		DefaultResponseErrorHandler(
			t.Context(),
			&muxTypesResponseError.ResponseError{ProblemDetail: problem_detail.New(http.StatusBadRequest)},
			writer,
		)
		if recorder.Code != http.StatusTeapot {
			t.Fatalf("expected the pre-written 418, got %d", recorder.Code)
		}
	})
}

// TestDefaultDoneCallback verifies that a response served is logged at debug level, and that a
// logger set above it is not asked to build a record it would drop.
//
//nolint:paralleltest // The cases set the process-wide default logger, so they run one at a time.
func TestDefaultDoneCallback(t *testing.T) {
	testCases := []struct {
		name     string
		level    slog.Level
		expected bool
	}{
		{name: "debug", level: slog.LevelDebug, expected: true},
		{name: "info", level: slog.LevelInfo},
		{name: "error", level: slog.LevelError},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var buffer bytes.Buffer

			previous := slog.Default()
			t.Cleanup(func() { slog.SetDefault(previous) })
			slog.SetDefault(
				slog.New(slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: testCase.level})),
			)

			DefaultDoneCallback(t.Context())

			logged := strings.Contains(buffer.String(), ResponseServedMessage)
			if logged != testCase.expected {
				t.Errorf("logged: got %t, want %t (%q)", logged, testCase.expected, buffer.String())
			}

			if !testCase.expected {
				return
			}

			for _, expected := range []string{`"action":"http_response_served"`, `"level":"DEBUG"`} {
				if !strings.Contains(buffer.String(), expected) {
					t.Errorf("the record lacks %s: %s", expected, buffer.String())
				}
			}
		})
	}
}

// TestResponseServedDuration verifies that a response served is logged with how long the request
// took, from when the mux began to handle it, and with no duration where that is not known.
//
//nolint:paralleltest // The cases set the process-wide default logger, so they run one at a time.
func TestResponseServedDuration(t *testing.T) {
	const took = 250 * time.Millisecond

	callbacks := []struct {
		name     string
		callback func(context.Context)
	}{
		{name: "default", callback: DefaultDoneCallback},
		{name: "response served", callback: ResponseServedCallback(slog.LevelInfo)},
	}

	testCases := []struct {
		name string
		// httpContext is the HTTP context the callback is given, started where started says so.
		httpContext bool
		started     bool
		expected    *int64
	}{
		{name: "started", httpContext: true, started: true, expected: new(took.Nanoseconds())},
		{name: "no start recorded", httpContext: true},
		{name: "no http context"},
	}

	for _, callback := range callbacks {
		for _, testCase := range testCases {
			t.Run(callback.name+"/"+testCase.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var buffer bytes.Buffer

					previous := slog.Default()
					t.Cleanup(func() { slog.SetDefault(previous) })
					slog.SetDefault(
						slog.New(slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug})),
					)

					ctx := t.Context()
					if testCase.httpContext {
						httpContext := &altshiftHttpTypes.HttpContext{}
						if testCase.started {
							httpContext.Started = time.Now()
						}
						ctx = altshiftHttpContext.WithHttpContextValue(ctx, httpContext)
					}

					// The bubble's clock moves only when everything in it waits, so the request
					// took exactly this long.
					time.Sleep(took)
					callback.callback(ctx)

					var record struct {
						Event struct {
							Action   string `json:"action"`
							Duration *int64 `json:"duration"`
						} `json:"event"`
					}
					if err := json.Unmarshal(buffer.Bytes(), &record); err != nil {
						t.Fatalf("json unmarshal: %v (%q)", err, buffer.String())
					}
					if record.Event.Action != "http_response_served" {
						t.Errorf("action: got %q (%s)", record.Event.Action, buffer.String())
					}

					switch {
					case testCase.expected == nil && record.Event.Duration != nil:
						t.Errorf("duration: got %d, want none", *record.Event.Duration)
					case testCase.expected != nil && record.Event.Duration == nil:
						t.Errorf("duration: got none, want %d (%s)", *testCase.expected, buffer.String())
					case testCase.expected != nil && *record.Event.Duration != *testCase.expected:
						t.Errorf("duration: got %d, want %d", *record.Event.Duration, *testCase.expected)
					}
				})
			})
		}
	}
}
