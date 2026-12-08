package mux

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor/http_context_extractor_config"
	altshiftLog "github.com/altshiftab/utils_go/pkg/log"
	"github.com/altshiftab/utils_go/pkg/log/context_logger"
	"github.com/altshiftab/utils_go/pkg/schema"
)

var errClientGone = errors.New("the client has gone")

// failingWriter is a client that went away once the headers were sent: every write of the body fails.
type failingWriter struct {
	*httptest.ResponseRecorder
}

func (writer *failingWriter) Write([]byte) (int, error) {
	return 0, errClientGone
}

// A response that cannot be written is logged as an error, and what it said must stay out of that
// entry as it stays out of the request's own: the body masks of the HTTP context do not reach an
// error's values.
//
//nolint:paralleltest // Swaps the default logger, which is global, to read what is logged.
func TestMux_WriteFailureLogsNoBody(t *testing.T) {
	const secret = "the-decrypted-secret"

	testCases := []struct {
		name      string
		sensitive bool
	}{
		{name: "a body"},
		{name: "a sensitive body", sensitive: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			mux := New(&endpointPkg.Endpoint{
				Path:   "/x",
				Method: http.MethodGet,
				Public: true,
				Handler: func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					return &muxResponse.Response{Body: []byte(secret), SensitiveBody: testCase.sensitive}, nil
				},
			})

			var buffer bytes.Buffer
			// Every body masked, as a service whose bodies are secrets logs them.
			everything := &schema.Url{}
			extractor := http_context_extractor.New(
				http_context_extractor_config.WithMaskedRequestBodyUrls(everything),
				http_context_extractor_config.WithMaskedResponseBodyUrls(everything),
			)
			logger := context_logger.New(
				slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug}),
				&altshiftLog.ErrorContextExtractor{ContextExtractors: []altshiftLog.ContextExtractor{extractor}},
				extractor,
			)
			previous := slog.Default()
			slog.SetDefault(logger)
			t.Cleanup(func() { slog.SetDefault(previous) })

			mux.ServeHTTP(&failingWriter{ResponseRecorder: httptest.NewRecorder()}, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))

			logged := buffer.String()
			if !strings.Contains(logged, "write response") {
				t.Fatalf("the failed write was not logged: %s", logged)
			}
			// %#v writes a byte slice as hexadecimal, so the body is looked for in both forms.
			hexadecimal := strings.TrimSuffix(strings.TrimPrefix(fmt.Sprintf("%#v", []byte(secret)), "[]byte{"), "}")
			for _, form := range []string{secret, hexadecimal} {
				if strings.Contains(logged, form) {
					t.Errorf("the body was logged: %s", logged)
				}
			}
		})
	}
}
