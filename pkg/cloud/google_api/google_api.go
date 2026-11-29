// Package google_api reads what a Google API says when it refuses a request,
// and offers the retry policy that follows from it.
//
// The envelope here is the one every Google API answers an error in, rather
// than any one service's, which is why it sits above them rather than in one of
// them. (google_ai/gemini's RetryAfterFromResponse reads the same envelope for
// the delay it advises, and would sit here as well.)
package google_api

import (
	"encoding/json/v2"
	"errors"
	"net/http"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	altshiftHttpErrors "github.com/altshiftab/utils_go/pkg/http/errors"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config/retry_config/response_checker"
	"github.com/altshiftab/utils_go/pkg/oauth2/types/transport"
)

// The reasons a Google API refuses with 403 for having been asked too often,
// rather than for the caller not being allowed. They come back in a second, or
// tomorrow; a refusal for permission does not come back at all.
var rateLimitReasons = map[string]struct{}{
	"rateLimitExceeded":     {},
	"userRateLimitExceeded": {},
	"quotaExceeded":         {},
	"dailyLimitExceeded":    {},
}

// errorEnvelope is the shape a Google API answers an error in.
type errorEnvelope struct {
	Error *apiError `json:"error"`
}

type apiError struct {
	Errors  []*apiErrorItem `json:"errors"`
	Status  string          `json:"status"`
	Message string          `json:"message"`
}

type apiErrorItem struct {
	Reason string `json:"reason"`
}

// IsRateLimited says whether the refusal was for the request having been made
// too often. Google reports that as 429, or -- and this is the case a status
// code alone cannot tell apart from a refusal for want of permission -- as 403
// with a reason in the body saying so.
func IsRateLimited(response *http.Response, responseBody []byte) bool {
	if response == nil {
		return false
	}

	switch response.StatusCode {
	case http.StatusTooManyRequests:
		return true
	case http.StatusForbidden:
		return hasRateLimitReason(responseBody)
	default:
		return false
	}
}

func hasRateLimitReason(responseBody []byte) bool {
	if len(responseBody) == 0 {
		return false
	}

	var envelope errorEnvelope
	if err := json.Unmarshal(responseBody, &envelope); err != nil || envelope.Error == nil {
		return false
	}

	if envelope.Error.Status == "RESOURCE_EXHAUSTED" {
		return true
	}

	for _, item := range envelope.Error.Errors {
		if item == nil {
			continue
		}
		if _, ok := rateLimitReasons[item.Reason]; ok {
			return true
		}
	}

	return false
}

// RetryResponseChecker is retry_config.DefaultResponseChecker plus the refusal
// only the body reveals. Wire it into a fetch's retry configuration when
// talking to a Google API; without it, a caller refused for asking too often
// gives up as though it had been refused outright.
var RetryResponseChecker = response_checker.New(
	func(response *http.Response, responseBody []byte, err error) bool {
		if response == nil {
			// A credential the token endpoint refused is refused again on
			// every attempt. Anything else that came back with nothing at
			// all -- a refused connection, a timeout -- is the network's to
			// have caused, and may not happen again.
			if IsRefusedCredential(err) {
				return false
			}
			return err != nil
		}

		return response.StatusCode >= http.StatusInternalServerError ||
			IsRateLimited(response, responseBody)
	},
)

// IsRefusedCredential says whether err is a request's failure to get a token
// because the token endpoint refused the credential (a refresh token revoked or
// awaiting reauthentication, a key disabled), rather than because it could not
// be reached or was overloaded. Asking again does not help.
func IsRefusedCredential(err error) bool {
	tokenError, ok := errors.AsType[*transport.TokenError](err)
	if !ok {
		return false
	}

	statusError, ok := errors.AsType[*altshiftHttpErrors.Non2xxStatusCodeError](tokenError)
	if !ok {
		return false
	}

	code := statusError.StatusCode
	return code >= http.StatusBadRequest && code < http.StatusInternalServerError && code != http.StatusTooManyRequests
}

// ErrorMessage returns the message a Google API gave for refusing a request
// ("Requested voice not found.", "This request contains sentences that are too
// long."), or "" when err carries none. A fetch's error says only that the
// status was not 2xx; the reason is in the response body, which the error
// carries in its HTTP context.
func ErrorMessage(err error) string {
	for _, extendedError := range extendedErrors(err) {
		contextPointer := extendedError.Context
		if contextPointer == nil || *contextPointer == nil {
			continue
		}

		httpContext, ok := (*contextPointer).Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext)
		if !ok || httpContext == nil || len(httpContext.ResponseBody) == 0 {
			continue
		}

		var envelope errorEnvelope
		if err := json.Unmarshal(httpContext.ResponseBody, &envelope); err != nil || envelope.Error == nil {
			continue
		}
		if message := envelope.Error.Message; message != "" {
			return message
		}
	}

	return ""
}

// extendedErrors returns every *altshiftErrors.ExtendedError in err's tree, outermost first.
func extendedErrors(err error) []*altshiftErrors.ExtendedError {
	var found []*altshiftErrors.ExtendedError
	pending := []error{err}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		if current == nil {
			continue
		}

		if extendedError, ok := current.(*altshiftErrors.ExtendedError); ok { //nolint:errorlint // Walking the tree by hand: each node is looked at as it is.
			found = append(found, extendedError)
		}

		switch unwrapper := current.(type) { //nolint:errorlint // Walking the tree by hand, one level at a time.
		case interface{ Unwrap() error }:
			pending = append(pending, unwrapper.Unwrap())
		case interface{ Unwrap() []error }:
			pending = append(pending, unwrapper.Unwrap()...)
		}
	}

	return found
}
