package google_api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	altshiftHttpErrors "github.com/altshiftab/utils_go/pkg/http/errors"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/oauth2/types/transport"
)

var errBoom = errors.New("boom")

// refusal is the error a fetch answered with status gives, as the token endpoint's refusal comes wrapped.
func refusal(status int) error {
	return altshiftErrors.New(fmt.Errorf("fetch: %w", altshiftErrors.NewWithTrace(&altshiftHttpErrors.Non2xxStatusCodeError{StatusCode: status})))
}

// clientError is what http.Client.Do returns when its transport could not get a token.
func clientError(err error) error {
	return &url.Error{Op: "Post", URL: "https://texttospeech.googleapis.com/v1/text:synthesize", Err: &transport.TokenError{Err: err}}
}

func TestIsRateLimited(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		response     *http.Response
		responseBody string
		want         bool
	}{
		{
			name:     "too many requests",
			response: &http.Response{StatusCode: http.StatusTooManyRequests},
			want:     true,
		},
		{
			// The case the status code cannot tell on its own, and the reason
			// the checker is given the body at all.
			name:         "forbidden for asking too often",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"userRateLimitExceeded"}],"status":"PERMISSION_DENIED"}}`,
			want:         true,
		},
		{
			name:         "forbidden by the newer spelling",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: `{"error":{"code":403,"status":"RESOURCE_EXHAUSTED"}}`,
			want:         true,
		},
		{
			name:         "quota for the day",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: `{"error":{"errors":[{"reason":"dailyLimitExceeded"}]}}`,
			want:         true,
		},
		{
			// Refused for want of permission, which will be refused again: the
			// delegation not granted, the scope not the one granted.
			name:         "forbidden for want of permission",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: `{"error":{"code":403,"errors":[{"domain":"global","reason":"forbidden"}],"status":"PERMISSION_DENIED"}}`,
			want:         false,
		},
		{
			name:     "forbidden with no body to read",
			response: &http.Response{StatusCode: http.StatusForbidden},
			want:     false,
		},
		{
			name:         "forbidden with a body that is not JSON",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: "<html>no</html>",
			want:         false,
		},
		{
			name:     "not found",
			response: &http.Response{StatusCode: http.StatusNotFound},
			want:     false,
		},
		{
			name:     "success",
			response: &http.Response{StatusCode: http.StatusOK},
			want:     false,
		},
		{
			name: "no response at all",
			want: false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := IsRateLimited(testCase.response, []byte(testCase.responseBody)); got != testCase.want {
				t.Errorf("IsRateLimited() = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestRetryResponseChecker(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		response     *http.Response
		responseBody string
		err          error
		want         bool
	}{
		{
			name:         "rate limited in the body",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`,
			want:         true,
		},
		{
			name:     "server error",
			response: &http.Response{StatusCode: http.StatusInternalServerError},
			want:     true,
		},
		{
			name:     "too many requests",
			response: &http.Response{StatusCode: http.StatusTooManyRequests},
			want:     true,
		},
		{
			// Nothing came back: the network's to have caused, and it may not
			// happen again.
			name: "no response, an error",
			err:  errBoom,
			want: true,
		},
		{
			name: "no response and no error",
			want: false,
		},
		{
			// Every attempt would be refused the same way.
			name: "no response, the credential refused",
			err:  clientError(refusal(http.StatusBadRequest)),
			want: false,
		},
		{
			name: "no response, the token endpoint unreachable",
			err:  clientError(errBoom),
			want: true,
		},
		{
			name: "no response, the token endpoint overloaded",
			err:  clientError(refusal(http.StatusServiceUnavailable)),
			want: true,
		},
		{
			name:         "refused outright",
			response:     &http.Response{StatusCode: http.StatusForbidden},
			responseBody: `{"error":{"errors":[{"reason":"forbidden"}]}}`,
			want:         false,
		},
		{
			name:     "gone",
			response: &http.Response{StatusCode: http.StatusNotFound},
			want:     false,
		},
		{
			name:     "success",
			response: &http.Response{StatusCode: http.StatusOK},
			want:     false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := RetryResponseChecker.Check(testCase.response, []byte(testCase.responseBody), testCase.err)
			if got != testCase.want {
				t.Errorf("Check() = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestIsRefusedCredential(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "refused with 400", err: clientError(refusal(http.StatusBadRequest)), want: true},
		{name: "refused with 401", err: clientError(refusal(http.StatusUnauthorized)), want: true},
		{name: "asked too often", err: clientError(refusal(http.StatusTooManyRequests)), want: false},
		{name: "a server error", err: clientError(refusal(http.StatusInternalServerError)), want: false},
		{name: "unreachable", err: clientError(errBoom), want: false},
		{name: "a refusal of the request, not of the token", err: refusal(http.StatusBadRequest), want: false},
		{name: "no error", err: nil, want: false},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := IsRefusedCredential(testCase.err); got != testCase.want {
				t.Errorf("IsRefusedCredential() = %v, want %v", got, testCase.want)
			}
		})
	}
}

// fetchRefusal is the error a fetch gives for a refusal with the body given, the body in its HTTP context.
func fetchRefusal(body string) error {
	httpContext := &altshiftHttpTypes.HttpContext{ResponseBody: []byte(body)}
	ctx := altshiftHttpContext.WithHttpContextValue(context.Background(), httpContext)
	inner := altshiftErrors.NewWithTraceCtx(ctx, &altshiftHttpErrors.Non2xxStatusCodeError{StatusCode: http.StatusBadRequest})
	return altshiftErrors.New(fmt.Errorf("fetch json: %w", altshiftErrors.New(fmt.Errorf("fetch: %w", inner))))
}

func TestErrorMessage(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "a refusal with a message",
			err:  fetchRefusal(`{"error":{"code":400,"message":"Requested voice not found.","status":"INVALID_ARGUMENT"}}`),
			want: "Requested voice not found.",
		},
		{name: "a refusal without a message", err: fetchRefusal(`{"error":{"code":400}}`), want: ""},
		{name: "a body that is not json", err: fetchRefusal(`<html>Bad Request</html>`), want: ""},
		{name: "no body", err: fetchRefusal(""), want: ""},
		{name: "no http context", err: refusal(http.StatusBadRequest), want: ""},
		{name: "a plain error", err: errBoom, want: ""},
		{name: "no error", err: nil, want: ""},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := ErrorMessage(testCase.err); got != testCase.want {
				t.Errorf("ErrorMessage() = %q, want %q", got, testCase.want)
			}
		})
	}
}
