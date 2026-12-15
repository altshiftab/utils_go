package mux

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader/body_setting"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/rate_limiting"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/problem_detail"
)

// labelConverter renders a problem detail as "<label> <status>", so a test can tell which
// converter rendered a response.
func labelConverter(label string) muxResponseError.ProblemDetailConverter {
	return muxResponseError.ProblemDetailConverterFunction(
		func(detail *problem_detail.Detail, _ *altshiftHttpTypes.ContentNegotiation) ([]byte, string, error) {
			return fmt.Appendf(nil, "%s %d", label, detail.Status), "text/x-" + label, nil
		},
	)
}

func failingHandler(status int) endpointPkg.Handler {
	return func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
		return nil, &muxResponseError.ResponseError{ProblemDetail: problem_detail.New(status)}
	}
}

func TestMux_EndpointProblemDetailConverter(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		endpoint   *endpointPkg.Endpoint
		method     string
		path       string
		body       string
		repeat     int
		wantStatus int
		wantBody   string
	}{
		{
			name: "handler error",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodGet, Public: true,
				Handler:                failingHandler(http.StatusConflict),
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/x",
			wantStatus: http.StatusConflict, wantBody: "endpoint 409",
		},
		{
			name: "authentication refusal",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodGet,
				AuthenticationParser: anyParser(nil, &muxResponseError.ResponseError{
					ProblemDetail: problem_detail.New(http.StatusUnauthorized),
				}),
				Handler:                failingHandler(http.StatusTeapot),
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/x",
			wantStatus: http.StatusUnauthorized, wantBody: "endpoint 401",
		},
		{
			name: "body loader refusal",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodPost, Public: true,
				BodyLoader:             &body_loader.Loader{Setting: body_setting.Required},
				Handler:                failingHandler(http.StatusTeapot),
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodPost, path: "/x",
			wantStatus: http.StatusLengthRequired, wantBody: "endpoint 411",
		},
		{
			name: "rate limit refusal",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodGet, Public: true,
				RateLimitingConfiguration: &rate_limiting.RateLimitingConfiguration{
					NumRequests:          1,
					NumSecondsExpiration: 3600,
				},
				Handler: func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					return nil, nil
				},
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/x", repeat: 1,
			wantStatus: http.StatusTooManyRequests, wantBody: "endpoint 429",
		},
		{
			name: "an error's own converter is kept",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodGet, Public: true,
				Handler: func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					return nil, &muxResponseError.ResponseError{
						ProblemDetail:          problem_detail.New(http.StatusConflict),
						ProblemDetailConverter: labelConverter("error"),
					}
				},
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/x",
			wantStatus: http.StatusConflict, wantBody: "error 409",
		},
		{
			name: "no endpoint converter falls back to the mux's",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodGet, Public: true,
				Handler: failingHandler(http.StatusConflict),
			},
			method: http.MethodGet, path: "/x",
			wantStatus: http.StatusConflict, wantBody: "mux 409",
		},
		{
			name: "an unknown path is the mux's",
			endpoint: &endpointPkg.Endpoint{
				Path: "/x", Method: http.MethodGet, Public: true,
				Handler:                failingHandler(http.StatusConflict),
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/y",
			wantStatus: http.StatusNotFound, wantBody: "mux 404",
		},
		{
			name: "a subtree endpoint renders errors below its path",
			endpoint: &endpointPkg.Endpoint{
				Path: "/scim/v2", Method: http.MethodGet, Public: true, Subtree: true,
				Handler: func(request *http.Request, _ []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					if request.URL.Path != "/scim/v2/Users/1" {
						return nil, &muxResponseError.ResponseError{ProblemDetail: problem_detail.New(http.StatusTeapot)}
					}
					return nil, &muxResponseError.ResponseError{ProblemDetail: problem_detail.New(http.StatusNotFound)}
				},
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/scim/v2/Users/1",
			wantStatus: http.StatusNotFound, wantBody: "endpoint 404",
		},
		{
			name: "a subtree endpoint answers below its path",
			endpoint: &endpointPkg.Endpoint{
				Path: "/scim/v2", Method: http.MethodGet, Public: true, Subtree: true,
				Handler: func(request *http.Request, _ []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					return &muxResponse.Response{Body: []byte(request.URL.Path)}, nil
				},
				ProblemDetailConverter: labelConverter("endpoint"),
			},
			method: http.MethodGet, path: "/scim/v2/Users/1",
			wantStatus: http.StatusOK, wantBody: "/scim/v2/Users/1",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			mux := New(testCase.endpoint)
			mux.ProblemDetailConverter = labelConverter("mux")

			var recorder *httptest.ResponseRecorder
			for range testCase.repeat + 1 {
				recorder = httptest.NewRecorder()
				request := httptest.NewRequestWithContext(
					t.Context(),
					testCase.method,
					testCase.path,
					strings.NewReader(testCase.body),
				)
				mux.ServeHTTP(recorder, request)
			}

			if recorder.Code != testCase.wantStatus {
				t.Fatalf("got status %d, want %d (body %q)", recorder.Code, testCase.wantStatus, recorder.Body.String())
			}
			if body := recorder.Body.String(); body != testCase.wantBody {
				t.Fatalf("got body %q, want %q", body, testCase.wantBody)
			}
		})
	}
}
