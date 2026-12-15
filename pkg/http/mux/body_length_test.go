package mux

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader/body_setting"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
)

// TestMux_BodyOfUnknownLength sends bodies over a connection the way a client does when it does not
// say their length beforehand, chunked, and checks that the mux reads them as it reads a body that
// comes with a length: an optional or a required body reaches the handler, and the limits still hold.
func TestMux_BodyOfUnknownLength(t *testing.T) {
	t.Parallel()

	// echo answers with the length the server was told and the body the handler was given, so a case
	// shows both that the body came chunked and that it was read.
	echo := func(request *http.Request, body []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
		return &muxResponse.Response{Body: fmt.Appendf(nil, "%d %q", request.ContentLength, body)}, nil
	}

	mux := New(
		&endpointPkg.Endpoint{
			Path: "/optional", Method: http.MethodPost, Public: true,
			BodyLoader: &body_loader.Loader{Setting: body_setting.Optional, MaxBytes: 8},
			Handler:    echo,
		},
		&endpointPkg.Endpoint{
			Path: "/required", Method: http.MethodPost, Public: true,
			BodyLoader: &body_loader.Loader{Setting: body_setting.Required},
			Handler:    echo,
		},
		// No body loader: a DELETE accepts no body.
		&endpointPkg.Endpoint{Path: "/forbidden", Method: http.MethodDelete, Public: true, Handler: echo},
	)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	testCases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
		wantBody   string
	}{
		{
			name: "an optional body is read", method: http.MethodPost, path: "/optional", body: "hello",
			wantStatus: http.StatusOK, wantBody: `-1 "hello"`,
		},
		{
			name: "a required body is read", method: http.MethodPost, path: "/required", body: "hello",
			wantStatus: http.StatusOK, wantBody: `-1 "hello"`,
		},
		{
			name: "an empty required body is refused", method: http.MethodPost, path: "/required", body: "",
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "a body over the limit is refused", method: http.MethodPost, path: "/optional", body: "0123456789",
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name: "a body where none is accepted is refused", method: http.MethodDelete, path: "/forbidden", body: "x",
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name: "an empty body where none is accepted passes", method: http.MethodDelete, path: "/forbidden", body: "",
			wantStatus: http.StatusOK, wantBody: `-1 ""`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			request, err := http.NewRequestWithContext(
				t.Context(),
				testCase.method,
				server.URL+testCase.path,
				io.NopCloser(strings.NewReader(testCase.body)),
			)
			if err != nil {
				t.Fatalf("http new request with context: %v", err)
			}
			request.ContentLength = -1
			request.TransferEncoding = []string{"chunked"}

			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatalf("client do: %v", err)
			}
			defer func() { _ = response.Body.Close() }()
			responseBody, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatalf("io read all: %v", err)
			}

			if response.StatusCode != testCase.wantStatus {
				t.Fatalf("got status %d, want %d (body %q)", response.StatusCode, testCase.wantStatus, responseBody)
			}
			if testCase.wantBody != "" && string(responseBody) != testCase.wantBody {
				t.Fatalf("got body %q, want %q", responseBody, testCase.wantBody)
			}
		})
	}
}
