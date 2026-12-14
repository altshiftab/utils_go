package internal

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"

	altshiftContext "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	muxContext "github.com/altshiftab/utils_go/pkg/http/mux/context"
	muxErrors "github.com/altshiftab/utils_go/pkg/http/mux/errors"
	muxTypesResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	muxTypesResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response_writer"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
)

// The messages the mux logs an error response under. What is worth saying about one is in the HTTP
// context rather than here -- what was requested, and what came back -- so a log handler that reads
// that context may replace them with what it says. They are re-exported by the mux package, for a
// handler to match against by name rather than by a string written out a second time.
const (
	ClientErrorMessage    = "A client error occurred."
	ServerErrorMessage    = "A server error occurred."
	ResponseServedMessage = "An HTTP response was served."
)

// responseServedEvent is what a response served is logged as: the event, and how long the request
// took where the mux recorded when it began to handle it. The duration is from then until now, the
// response written; it is ECS's event.duration, in nanoseconds, and is left out where no start is
// known rather than written as zero, which would read as a request that took no time.
func responseServedEvent(ctx context.Context) slog.Attr {
	attributes := []any{
		slog.String("action", "http_response_served"),
		slog.String("reason", ResponseServedMessage),
	}

	httpContext, _ := ctx.Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext)
	if httpContext != nil && !httpContext.Started.IsZero() {
		attributes = append(attributes, slog.Int64("duration", time.Since(httpContext.Started).Nanoseconds()))
	}

	return slog.Group("event", attributes...)
}

// DefaultDoneCallback logs the response a mux has finished serving. It is logged at debug level,
// there being nothing wrong with a response that was served: what it is worth reading is the record
// of what was asked for and what came back, which a log handler reading the HTTP context adds.
//
// Whether anything comes of it is left to the level the logger is set to, rather than to a check of
// its own: a service whose logger is set to debug says so by being set to debug.
//
// The level is asked before the record is built rather than left to the logging call, which would
// build the attributes it is given and only then drop them. A service not logging at debug pays a
// level check per response and nothing else.
func DefaultDoneCallback(ctx context.Context) {
	if !slog.Default().Enabled(ctx, slog.LevelDebug) {
		return
	}

	slog.DebugContext(
		ctx,
		ResponseServedMessage,
		responseServedEvent(ctx),
	)
}

// ResponseServedCallback is a done callback that logs each response served at level, whatever more
// the logger is set to: a service that keeps the record of every request it served -- who asked for
// what, from where, and how it ended -- writes it at INFO, and has it whether or not it logs debug.
//
// The bodies of the request and the response are written only where the logger is at debug, as
// they are by DefaultDoneCallback. Below that the line is the summary of the request, and what was
// sent is the error lines' to write where a request failed.
func ResponseServedCallback(level slog.Level) func(context.Context) {
	return func(ctx context.Context) {
		logger := slog.Default()
		if !logger.Enabled(ctx, level) {
			return
		}

		if !logger.Enabled(ctx, slog.LevelDebug) {
			ctx = altshiftHttpContext.WithBodiesOmitted(ctx)
		}

		logger.Log(
			ctx,
			level,
			ResponseServedMessage,
			responseServedEvent(ctx),
		)
	}
}

func DefaultResponseErrorHandler(
	ctx context.Context,
	responseError *muxTypesResponseError.ResponseError,
	responseWriter *muxTypesResponse.ResponseWriter,
) {
	if responseError == nil {
		return
	}

	if responseWriter == nil {
		slog.ErrorContext(
			altshiftContext.WithError(
				ctx,
				altshiftErrors.NewWithTrace(nil_error.New("response writer")),
			),
			"The response writer is nil.",
		)
		return
	}

	var errorId string

	switch responseErrorType := responseError.Type(); responseErrorType {
	case muxTypesResponseError.ResponseErrorType_ClientError:
		defer func() {
			clientError := altshiftErrors.New(responseError.ClientError)
			clientError.Id = errorId
			slog.WarnContext(
				altshiftContext.WithError(ctx, clientError),
				ClientErrorMessage,
				slog.Group(
					"event",
					slog.String("reason", ClientErrorMessage),
					slog.String("action", "log_http_client_error"),
				),
			)
		}()
	case muxTypesResponseError.ResponseErrorType_ServerError:
		defer func() {
			serverError := altshiftErrors.New(responseError.ServerError)
			serverError.Id = errorId
			slog.ErrorContext(
				altshiftContext.WithError(ctx, serverError),
				ServerErrorMessage,
				slog.Group(
					"event",
					slog.String("reason", ServerErrorMessage),
					slog.String("action", "log_http_server_error"),
				),
			)
		}()
	case muxTypesResponseError.ResponseErrorType_Invalid:
		slog.ErrorContext(
			altshiftContext.WithError(
				ctx,
				altshiftErrors.NewWithTrace(muxErrors.ErrUnusableResponseError, responseError),
			),
			"An invalid response error type was encountered.",
		)
		return
	default:
		slog.ErrorContext(
			altshiftContext.WithError(
				ctx,
				altshiftErrors.NewWithTrace(
					fmt.Errorf("%w: %v", muxErrors.ErrUnexpectedResponseErrorType, responseErrorType),
				),
			),
			"An unexpected response error type was encountered.",
		)
		return
	}

	if responseWriter.WriteHeaderCalled {
		return
	}

	problemDetail, err := responseError.GetEffectiveProblemDetail()
	if err != nil {
		slog.ErrorContext(
			altshiftContext.WithError(
				ctx,
				altshiftErrors.NewWithTrace(
					fmt.Errorf("response error get effective problem detail: %w", err),
					responseError,
				),
			),
			"An error occurred when obtaining the effective response error problem detail.",
		)
		return
	}
	responseError.ProblemDetail = problemDetail
	errorId = problemDetail.Instance

	contentNegotiation, _ := ctx.Value(muxContext.ContentNegotiationContextKey).(*altshiftHttpTypes.ContentNegotiation)
	response, err := responseError.MakeResponse(contentNegotiation)
	if err != nil {
		slog.ErrorContext(
			altshiftContext.WithError(
				ctx,
				altshiftErrors.New(fmt.Errorf("make response error response: %w", err), responseError),
			),
			"An error occurred when making a response from a response error.",
		)
		return
	}

	var acceptEncoding *altshiftHttpTypes.AcceptEncoding
	if contentNegotiation != nil {
		acceptEncoding = contentNegotiation.AcceptEncoding
	}

	if err := responseWriter.WriteResponse(ctx, response, acceptEncoding); err != nil {
		slog.ErrorContext(
			altshiftContext.WithError(
				ctx,
				altshiftErrors.New(fmt.Errorf("write response: %w", err), responseError),
			),
			"An error occurred when writing an error response.",
		)
		return
	}

	if httpContext, ok := ctx.Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext); ok {
		httpContext.Response = &http.Response{
			StatusCode: responseWriter.WrittenStatusCode,
			Header:     responseWriter.Header(),
		}
		httpContext.ResponseBody = responseWriter.WrittenBody
		httpContext.ResponseBodySize = responseWriter.WrittenBodySize
	}
}
