package mux

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	altshiftContext "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	muxContext "github.com/altshiftab/utils_go/pkg/http/mux/context"
	muxErrors "github.com/altshiftab/utils_go/pkg/http/mux/errors"
	muxInternal "github.com/altshiftab/utils_go/pkg/http/mux/internal"
	muxInternalMux "github.com/altshiftab/utils_go/pkg/http/mux/internal/mux"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader/body_setting"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_parser"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	muxTypesFirewall "github.com/altshiftab/utils_go/pkg/http/mux/types/firewall_verdict"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/forwarded_headers"
	muxTypesMiddleware "github.com/altshiftab/utils_go/pkg/http/mux/types/middleware"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/request_parser"
	muxTypesResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxTypesResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	muxTypesResponseWriter "github.com/altshiftab/utils_go/pkg/http/mux/types/response_writer"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/userer"
	utils2 "github.com/altshiftab/utils_go/pkg/http/mux/utils"
	muxUtilsContentNegotiation "github.com/altshiftab/utils_go/pkg/http/mux/utils/content_negotiation"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/cache_control"
	"github.com/altshiftab/utils_go/pkg/http/types/content_security_policy"
	"github.com/altshiftab/utils_go/pkg/http/types/problem_detail"
	"github.com/altshiftab/utils_go/pkg/http/types/problem_detail/problem_detail_config"
	altshiftIter "github.com/altshiftab/utils_go/pkg/iter"
	"github.com/altshiftab/utils_go/pkg/utils"
)

const (
	contentSecurityPolicyHeaderName = "Content-Security-Policy"
)

// The messages the mux logs an error response under, for a log handler that reads the HTTP context
// to match against rather than write out a second time; see the internal package for what they are
// for.
const (
	ClientErrorMessage    = muxInternal.ClientErrorMessage
	ServerErrorMessage    = muxInternal.ServerErrorMessage
	ResponseServedMessage = muxInternal.ResponseServedMessage
)

// ResponseServedCallback is a done callback that logs each response served at level, the bodies only
// where the logger is at debug; see the internal package. Assign it to a mux's DoneCallback to keep
// the record of every request served at INFO.
func ResponseServedCallback(level slog.Level) func(context.Context) {
	return muxInternal.ResponseServedCallback(level)
}

type muxHttpContextContextType struct{}

var MuxHttpContextContextKey muxHttpContextContextType

// TODO: Do all of these need to be here, or can they be moved to the `Mux` struct?
type baseMux struct {
	SetContextKeyValuePairs [][2]any
	ResponseErrorHandler    func(context.Context, *muxTypesResponseError.ResponseError, *muxTypesResponseWriter.ResponseWriter)
	DoneCallback            func(context.Context)
	FirewallParser          request_parser.RequestParser[muxTypesFirewall.Verdict]
	DefaultHeaders          map[string]string
	DefaultDocumentHeaders  map[string]string
	Middleware              []muxTypesMiddleware.Middleware
	ProblemDetailConverter  muxTypesResponseError.ProblemDetailConverter
	// MaxStoredResponseBodySize is how much of each response's body is kept for the request's log line,
	// which renders at most its start; zero, the default, keeps all of it. The whole body is held until
	// the request ends otherwise, which for a large download or a stream left open is memory that nothing
	// reads. An inner mux leaves an outer one's setting alone unless it has one of its own.
	MaxStoredResponseBodySize int
	// TrustForwardedFor says that the proxy directly in front of the service appends the address it
	// accepted the connection from as the last entry of X-Forwarded-For, or replaces the header with
	// it, as Google's front end on Cloud Run and reverse_proxy do. The client is then read from the
	// right, ForwardedForHops entries in and past the entries of TrustedProxies; see
	// forwarded_headers.ClientAddress.
	TrustForwardedFor bool
	// ForwardedForHops is the position, counted from the right of X-Forwarded-For, of the entry
	// naming the client, the rightmost being 1: 2 behind Firebase Hosting, where a request arrives
	// with <client>,<Firebase edge>, and 1 behind Google's front end alone or behind reverse_proxy.
	// With 2, a request sent to a Cloud Run service's run.app address directly names any client it
	// likes. It is read only with TrustForwardedFor; 0, the zero value, is 1, and a negative one
	// resolves no client from the header. See forwarded_headers.ClientAddress.
	ForwardedForHops int
	// TrustClientHeaders makes the client's address X-Client-Ip-Address, ahead of X-Forwarded-For,
	// and, where it is that header that names the client, has the log record what the X-Client-*,
	// X-Server-Port and X-Tls-*-Fingerprint headers say; see forwarded_headers.ClientAddress for where
	// that is safe.
	TrustClientHeaders bool
	// TrustedProxies are the address ranges of proxies further out than the ones ForwardedForHops
	// counts, whose X-Forwarded-For entries are trusted to name who connected to them: Firebase
	// Hosting's edges, say, with ForwardedForHops 1. They are read only with TrustForwardedFor; see
	// forwarded_headers.ClientAddress. A VhostMux with TrustForwardedHost and any of them believes the
	// forwarded host only of a request whose rightmost entry is inside them, only with
	// TrustForwardedFor, and only from X-Forwarded-Host; see forwarded_headers.ResolveAuthority.
	//
	// The client is resolved into the HTTP context as the request arrives at the mux, so that what is
	// logged of it later reads the request as it came rather than whatever the context holds by then.
	// An inner mux keeps what an outer one resolved wherever the outer one trusted the proxies in
	// front with anything, whatever the inner one's own settings, and resolves the client itself only
	// where the outer one trusted nothing.
	TrustedProxies []netip.Prefix
}

type clientResolutionContextType struct{}

// clientResolutionContextKey carries the client a mux resolved from headers it trusted, for an inner
// mux to keep. It is set only where the mux trusted something, so that its absence tells an inner mux
// that nothing in front was trusted.
var clientResolutionContextKey clientResolutionContextType

// clientResolution is who a mux resolved the client of a request to be.
type clientResolution struct {
	address           string
	fromClientHeaders bool
}

// resolveClient resolves who the client of a request is, as the mux is configured to believe the
// proxies in front, or returns nil where it believes them in nothing.
func (bm *baseMux) resolveClient(header http.Header) *clientResolution {
	if !bm.TrustForwardedFor && !bm.TrustClientHeaders {
		return nil
	}

	hops := bm.ForwardedForHops
	if hops == 0 {
		hops = 1
	}

	address, fromClientHeaders := forwarded_headers.ClientAddress(
		header,
		bm.TrustForwardedFor,
		bm.TrustClientHeaders,
		hops,
		bm.TrustedProxies,
	)

	return &clientResolution{address: address, fromClientHeaders: fromClientHeaders}
}

//nolint:contextcheck,fatcontext // The request context is deliberately extended and reassigned via request.WithContext; contextcheck cannot track the chain, and the loop builds one derived context from the configured pairs.
func (bm *baseMux) ServeHttpWithCallback(
	originalResponseWriter http.ResponseWriter,
	request *http.Request,
	callback func(*http.Request, *muxTypesResponseWriter.ResponseWriter) (*muxTypesResponse.Response, *muxTypesResponseError.ResponseError),
) {
	if originalResponseWriter == nil {
		return
	}

	if request == nil {
		return
	}

	if callback == nil {
		return
	}

	responseErrorHandler := bm.ResponseErrorHandler
	if responseErrorHandler == nil {
		responseErrorHandler = muxInternal.DefaultResponseErrorHandler
	}

	// Create an HTTP context and populate it with the request and put it in the request context.

	// The client is the one an outer mux resolved where it trusted anything, and is resolved here
	// otherwise.
	ctx := request.Context()
	client, inherited := ctx.Value(clientResolutionContextKey).(*clientResolution)
	if !inherited {
		client = bm.resolveClient(request.Header)
	}

	httpContext := &altshiftHttpTypes.HttpContext{Request: request, Started: time.Now()}
	ctx = context.WithValue(ctx, MuxHttpContextContextKey, httpContext)
	if client != nil {
		httpContext.ClientAddress = client.address
		httpContext.TrustClientHeaders = client.fromClientHeaders
		if !inherited {
			ctx = context.WithValue(ctx, clientResolutionContextKey, client)
		}
	}
	request = request.WithContext(ctx)

	requestId := uuid.NewV7()
	if contextRequest := request.WithContext(
		context.WithValue(request.Context(), altshiftHttpContext.RequestIdContextKey, requestId.String()),
	); contextRequest != nil {
		request = contextRequest
	}

	if len(bm.SetContextKeyValuePairs) != 0 {
		ctx := request.Context()
		for _, pair := range bm.SetContextKeyValuePairs {
			ctx = context.WithValue(ctx, pair[0], pair[1])
		}
		if contextRequest := request.WithContext(ctx); contextRequest != nil {
			request = contextRequest
		}
	}

	// Use a custom response writer.

	var responseWriter *muxTypesResponseWriter.ResponseWriter

	// A mux served by another, as one of a vhost mux's is, writes to the writer of the one outside it.
	convertedResponseWriter, nested := originalResponseWriter.(*muxTypesResponseWriter.ResponseWriter)
	if nested {
		responseWriter = convertedResponseWriter
		originalResponseWriter = convertedResponseWriter.ResponseWriter

		responseWriter.DefaultHeaders = bm.DefaultHeaders
		responseWriter.DefaultDocumentHeaders = bm.DefaultDocumentHeaders
		if bm.MaxStoredResponseBodySize != 0 {
			responseWriter.MaxStoredBodySize = bm.MaxStoredResponseBodySize
		}
	} else {
		responseWriter = &muxTypesResponseWriter.ResponseWriter{
			ResponseWriter:         originalResponseWriter,
			DefaultHeaders:         bm.DefaultHeaders,
			DefaultDocumentHeaders: bm.DefaultDocumentHeaders,
			MaxStoredBodySize:      bm.MaxStoredResponseBodySize,
		}
	}

	responseWriter.IsHeadRequest = strings.EqualFold(request.Method, http.MethodHead)

	// Perform firewall check.

	verdict := muxTypesFirewall.Accept
	var firewallResponseError *muxTypesResponseError.ResponseError
	if firewallParser := bm.FirewallParser; !utils.IsNil(firewallParser) {
		verdict, firewallResponseError = firewallParser.Parse(request)
	}

	switch verdict {
	case muxTypesFirewall.Drop:
		hijacker, ok := originalResponseWriter.(http.Hijacker)
		if ok {
			connection, _, err := hijacker.Hijack()
			if err != nil {
				responseErrorHandler(
					altshiftHttpContext.WithHttpContextValue(request.Context(), httpContext),
					&muxTypesResponseError.ResponseError{
						ServerError: altshiftErrors.NewWithTrace(
							fmt.Errorf("response writer hijacker hijack: %w", err),
						),
					},
					responseWriter,
				)
			}
			if connection != nil {
				if err := connection.Close(); err != nil {
					slog.ErrorContext(
						altshiftContext.WithError(
							request.Context(),
							altshiftErrors.NewWithTrace(
								fmt.Errorf("connection close: %w", err),
							),
						),
						"An error occurred when closing a connection.",
					)
				}
			}
			return
		}

		// Trigger a termination of the connection.
		panic(http.ErrAbortHandler)
	case muxTypesFirewall.Reject:
		if firewallResponseError == nil {
			firewallResponseError = &muxTypesResponseError.ResponseError{
				ProblemDetail: problem_detail.New(http.StatusForbidden),
			}
		}
		responseErrorHandler(altshiftHttpContext.WithHttpContextValue(request.Context(), httpContext), firewallResponseError, responseWriter)
	default:
		for _, middleware := range bm.Middleware {
			if middleware != nil {
				if middlewareRequest := middleware(request); middlewareRequest != nil {
					request = middlewareRequest
				}
			}
		}

		var acceptEncoding *altshiftHttpTypes.AcceptEncoding

		if contentNegotiation, _ := muxUtilsContentNegotiation.GetContentNegotiation(request.Header, false); contentNegotiation != nil {
			request = request.WithContext(
				context.WithValue(request.Context(), muxContext.ContentNegotiationContextKey, contentNegotiation),
			)
			acceptEncoding = contentNegotiation.AcceptEncoding
		}

		// Respond to the request.

		response, responseError := callback(request, responseWriter)

		if !responseWriter.WriteHeaderCalled {
			if responseError != nil {
				responseErrorHandler(altshiftHttpContext.WithHttpContextValue(request.Context(), httpContext), responseError, responseWriter)
			} else {
				if response == nil {
					response = &muxTypesResponse.Response{}
				}

				if err := responseWriter.WriteResponse(request.Context(), response, acceptEncoding); err != nil {
					// The status and the size, never the response: its body is whatever the service
					// answered, which the HTTP context's body masks cover and an error's values do not.
					writeError := altshiftErrors.New(
						fmt.Errorf("write response: %w", err),
						response.StatusCode,
						len(response.Body),
					)

					// A client that leaves in the middle of a stream, as one seeking in a file does, is no
					// fault of the server's.
					failure := &muxTypesResponseError.ResponseError{ServerError: writeError}
					if responseWriter.StreamCut && request.Context().Err() != nil {
						failure = &muxTypesResponseError.ResponseError{ClientError: writeError}
					}

					responseErrorHandler(
						altshiftHttpContext.WithHttpContextValue(request.Context(), httpContext),
						failure,
						responseWriter,
					)
				}
			}
		}

		httpContext.Response = &http.Response{
			StatusCode: responseWriter.WrittenStatusCode,
			Header:     responseWriter.Header(),
		}
		httpContext.ResponseBody = responseWriter.WrittenBody
		httpContext.ResponseBodySize = responseWriter.WrittenBodySize
	}

	// Handle the case when no response was produced.

	if !responseWriter.WriteHeaderCalled {
		responseErrorHandler(
			altshiftHttpContext.WithHttpContextValue(request.Context(), httpContext),
			&muxTypesResponseError.ResponseError{
				ServerError: altshiftErrors.NewWithTrace(muxErrors.ErrNoResponseWritten),
			},
			responseWriter,
		)
	}

	if doneCallback := bm.DoneCallback; doneCallback != nil {
		doneCallback(altshiftHttpContext.WithHttpContextValue(request.Context(), httpContext))
	}

	// Returning would end the response as a whole one: net/http closes a chunked body with its last chunk,
	// and the client takes what it got for everything there was. The connection is cut instead, last of
	// all, which is the one way left to say that the rest is missing: by the outermost mux, so that each
	// has made its done callback.
	if responseWriter.StreamCut && !nested {
		panic(http.ErrAbortHandler)
	}
}

type Mux struct {
	baseMux
	EndpointMap map[string]map[string]*endpointPkg.Endpoint

	// What Add was given that the map cannot show afterwards, kept for Validate: how many endpoints
	// were nil, and which paths and methods had an endpoint replaced by another.
	nilEndpoints int
	replaced     map[endpointKey]struct{}
}

// endpointKey is what the mux tells endpoints apart by: the path, and the method in capitals.
type endpointKey struct {
	path   string
	method string
}

func muxHandleRequest(
	mux *Mux,
	request *http.Request,
	responseWriter http.ResponseWriter,
) (*muxTypesResponse.Response, *muxTypesResponseError.ResponseError) {
	if mux == nil {
		return nil, &muxTypesResponseError.ResponseError{
			ServerError: altshiftErrors.NewWithTrace(nil_error.New("mux")),
		}
	}

	if request == nil {
		return nil, &muxTypesResponseError.ResponseError{
			ServerError: altshiftErrors.NewWithTrace(nil_error.New("request")),
		}
	}

	requestHeader := request.Header
	if requestHeader == nil {
		return nil, &muxTypesResponseError.ResponseError{
			ServerError: altshiftErrors.NewWithTrace(nil_error.New("request header")),
		}
	}

	httpContext, ok := request.Context().Value(MuxHttpContextContextKey).(*altshiftHttpTypes.HttpContext)
	if !ok {
		return nil, &muxTypesResponseError.ResponseError{
			ServerError: altshiftErrors.NewWithTrace(muxErrors.ErrCouldNotObtainHttpContext),
		}
	}
	if httpContext == nil {
		return nil, &muxTypesResponseError.ResponseError{
			ServerError: altshiftErrors.NewWithTrace(nil_error.New("http context")),
		}
	}

	// Locate the endpoint.

	endpoint, methodToEndpoint, responseError := muxInternalMux.GetEndpoint(
		mux.EndpointMap,
		request,
	)
	if responseError != nil {
		return nil, responseError
	}

	// There exists no endpoint for the given method,
	if endpoint == nil {
		// and for no other methods either, which is an error (as "Not Found" should be produced by `GetEndpoint`)
		if len(methodToEndpoint) == 0 {
			return nil, &muxTypesResponseError.ResponseError{
				ServerError: altshiftErrors.NewWithTrace(nil_error.New("endpoint specification")),
			}
		}

		return handleUnmatchedMethod(request, requestHeader, methodToEndpoint)
	}

	response, responseError := serveEndpoint(endpoint, request, responseWriter, requestHeader, httpContext)
	if responseError != nil && responseError.ProblemDetailConverter == nil {
		responseError.ProblemDetailConverter = endpoint.ProblemDetailConverter
	}

	return response, responseError
}

// serveEndpoint answers a request routed to endpoint: CORS, rate limiting, fetch metadata,
// authentication, the URL, header and body parsers, and the response.
func serveEndpoint(
	endpoint *endpointPkg.Endpoint,
	request *http.Request,
	responseWriter http.ResponseWriter,
	requestHeader http.Header,
	httpContext *altshiftHttpTypes.HttpContext,
) (*muxTypesResponse.Response, *muxTypesResponseError.ResponseError) {
	corsHeaderEntries, responseError := endpointCorsHeaderEntries(endpoint, request)
	if responseError != nil {
		return nil, responseError
	}

	// Perform rate limiting, if specified.

	if rateLimitingConfiguration := endpoint.RateLimitingConfiguration; rateLimitingConfiguration != nil {
		if responseError := muxInternalMux.HandleRateLimiting(rateLimitingConfiguration, request, httpContext.ClientAddress); responseError != nil {
			responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
			return nil, responseError
		}
	}

	// Examine fetch metadata

	if !endpoint.DisableFetchMetadata {
		if responseError := muxInternalMux.HandleFetchMetadata(requestHeader, request.Method); responseError != nil {
			responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
			return nil, responseError
		}
	}

	// Check authentication.

	if authenticationParser := endpoint.AuthenticationParser; !utils.IsNil(authenticationParser) {
		parsedAuthentication, responseError := authenticationParser.Parse(request)
		if responseError != nil {
			responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
			return nil, responseError
		}

		request = request.WithContext(
			context.WithValue(request.Context(), utils2.ParsedRequestAuthenticationContextKey, parsedAuthentication),
		)

		if usererAuthenticationData, ok := parsedAuthentication.(userer.Userer); ok {
			if !utils.IsNil(usererAuthenticationData) {
				httpContext.User = usererAuthenticationData.GetUser()
			}
		}
	}

	// Obtain the parsed url.

	if urlParser := endpoint.UrlParser; !utils.IsNil(urlParser) {
		parsedUrl, responseError := urlParser.Parse(request)
		if responseError != nil {
			responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
			return nil, responseError
		}

		request = request.WithContext(
			context.WithValue(request.Context(), utils2.ParsedRequestUrlContextKey, parsedUrl),
		)
	}

	// Obtain the parsed header.

	if headerParser := endpoint.HeaderParser; !utils.IsNil(headerParser) {
		parsedHeader, responseError := headerParser.Parse(request)
		if responseError != nil {
			responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
			return nil, responseError
		}

		request = request.WithContext(
			context.WithValue(request.Context(), utils2.ParsedRequestHeaderContextKey, parsedHeader),
		)
	}

	// Validate and obtain the request body.
	request, requestBody, responseError := handleRequestBody(endpoint, request, responseWriter, requestHeader, httpContext)
	if responseError != nil {
		responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
		return nil, responseError
	}

	// Produce the response (handler and/or static content).
	response, responseError := produceResponse(endpoint, request, requestBody, requestHeader)
	if responseError != nil {
		responseError.Headers = append(responseError.Headers, corsHeaderEntries...)
		return nil, responseError
	}
	if response == nil {
		response = &muxTypesResponse.Response{}
	}

	response.Headers = append(response.Headers, corsHeaderEntries...)
	return response, nil
}

// handleUnmatchedMethod produces the response for a request whose path exists but whose
// method has no endpoint: an OPTIONS response (optionally with CORS preflight headers) or
// a 405 Method Not Allowed. methodToEndpoint must be non-empty.
func handleUnmatchedMethod(
	request *http.Request,
	requestHeader http.Header,
	methodToEndpoint map[string]*endpointPkg.Endpoint,
) (*muxTypesResponse.Response, *muxTypesResponseError.ResponseError) {
	var allowedMethods []string
	var corsEndpoints []*endpointPkg.Endpoint

	for method, otherEndpoint := range methodToEndpoint {
		if otherEndpoint == nil {
			continue
		}

		allowedMethods = append(allowedMethods, method)

		if corsParser := otherEndpoint.CorsParser; !utils.IsNil(corsParser) {
			corsEndpoints = append(corsEndpoints, otherEndpoint)
		}
	}

	if _, ok := methodToEndpoint[http.MethodHead]; !ok {
		if _, ok := methodToEndpoint[http.MethodGet]; ok {
			allowedMethods = append(allowedMethods, http.MethodHead)
		}
	}
	if _, ok := methodToEndpoint[http.MethodOptions]; !ok {
		allowedMethods = append(allowedMethods, http.MethodOptions)
	}
	slices.Sort(allowedMethods)

	expectedMethodsString := strings.Join(allowedMethods, ", ")
	headerEntries := []*muxTypesResponse.HeaderEntry{{Name: "Allow", Value: expectedMethodsString}}

	if strings.EqualFold(request.Method, http.MethodOptions) {
		if len(corsEndpoints) > 0 {
			var corsConfiguration altshiftHttpTypes.CorsConfiguration
			accessControlRequestMethod := strings.ToUpper(requestHeader.Get("Access-Control-Request-Method"))
			accessControlRequestHeaders := requestHeader.Get("Access-Control-Request-Headers")

			for _, corsEndpoint := range corsEndpoints {
				method := strings.ToUpper(corsEndpoint.Method)
				if method != accessControlRequestMethod {
					continue
				}

				corsParser := corsEndpoint.CorsParser
				// Sanity check. Should not be `nil` based on the previous check.
				if utils.IsNil(corsParser) {
					return nil, &muxTypesResponseError.ResponseError{
						ServerError: altshiftErrors.NewWithTrace(
							nil_error.NewWithInstance("request parser", "cors"),
						),
					}
				}

				endpointCorsConfiguration, responseError := corsParser.Parse(request)
				if responseError != nil {
					return nil, responseError
				}
				if endpointCorsConfiguration == nil {
					continue
				}

				corsConfiguration.Origin = endpointCorsConfiguration.Origin
				corsConfiguration.Headers = endpointCorsConfiguration.Headers
				corsConfiguration.Credentials = endpointCorsConfiguration.Credentials
				corsConfiguration.MaxAge = endpointCorsConfiguration.MaxAge

				// The preflight answers for the method it asks about, as that method's parser
				// allows, and no other. A browser caches every method listed for the origin, the
				// URL and the credentials mode, and sends any of them later without a preflight of
				// its own, so a method at the path whose parser refuses the origin would be sent
				// with the user's cookies on the strength of another method's parser.
				corsConfiguration.Methods = []string{method}
				if method == http.MethodGet {
					corsConfiguration.Methods = append(corsConfiguration.Methods, http.MethodHead)
				}
			}

			if origin := corsConfiguration.Origin; origin != "" {
				headerEntries = append(
					headerEntries,
					&muxTypesResponse.HeaderEntry{Name: "Access-Control-Allow-Origin", Value: origin},
				)
			}

			if methods := corsConfiguration.Methods; len(methods) > 0 {
				uniqueMethods := altshiftIter.Set(methods)
				slices.Sort(uniqueMethods)

				headerEntries = append(
					headerEntries,
					&muxTypesResponse.HeaderEntry{Name: "Access-Control-Allow-Methods", Value: strings.Join(uniqueMethods, ", ")},
				)
			}

			if headers := corsConfiguration.Headers; len(headers) > 0 && accessControlRequestHeaders != "" {
				headerEntries = append(
					headerEntries,
					&muxTypesResponse.HeaderEntry{Name: "Access-Control-Allow-Headers", Value: strings.Join(headers, ", ")},
				)
			}

			if credentials := corsConfiguration.Credentials; credentials {
				headerEntries = append(
					headerEntries,
					&muxTypesResponse.HeaderEntry{Name: "Access-Control-Allow-Credentials", Value: "true"},
				)
			}

			if maxAge := corsConfiguration.MaxAge; maxAge > 0 {
				headerEntries = append(
					headerEntries,
					&muxTypesResponse.HeaderEntry{Name: "Access-Control-Max-Age", Value: strconv.Itoa(maxAge)},
				)
			}
		}

		return &muxTypesResponse.Response{Headers: headerEntries}, nil
	}

	return nil, &muxTypesResponseError.ResponseError{
		ProblemDetail: problem_detail.New(
			http.StatusMethodNotAllowed,
			problem_detail_config.WithDetail(fmt.Sprintf("Expected %s.", expectedMethodsString)),
		),
		Headers: headerEntries,
	}
}

// endpointCorsHeaderEntries computes the CORS response headers for the matched endpoint's
// actual (non-preflight) request from its CorsParser.
func endpointCorsHeaderEntries(
	endpoint *endpointPkg.Endpoint,
	request *http.Request,
) ([]*muxTypesResponse.HeaderEntry, *muxTypesResponseError.ResponseError) {
	corsParser := endpoint.CorsParser
	if utils.IsNil(corsParser) {
		return nil, nil
	}

	corsConfiguration, responseError := corsParser.Parse(request)
	if responseError != nil {
		return nil, responseError
	}
	if corsConfiguration == nil {
		return nil, nil
	}

	var corsHeaderEntries []*muxTypesResponse.HeaderEntry
	if origin := corsConfiguration.Origin; origin != "" {
		corsHeaderEntries = append(
			corsHeaderEntries,
			&muxTypesResponse.HeaderEntry{Name: "Access-Control-Allow-Origin", Value: origin},
		)
	}
	if credentials := corsConfiguration.Credentials; credentials {
		corsHeaderEntries = append(
			corsHeaderEntries,
			&muxTypesResponse.HeaderEntry{Name: "Access-Control-Allow-Credentials", Value: "true"},
		)
	}
	if exposeHeaders := corsConfiguration.ExposeHeaders; len(exposeHeaders) > 0 {
		corsHeaderEntries = append(
			corsHeaderEntries,
			&muxTypesResponse.HeaderEntry{
				Name:  "Access-Control-Expose-Headers",
				Value: strings.Join(exposeHeaders, ", "),
			},
		)
	}

	return corsHeaderEntries, nil
}

// handleRequestBody validates and obtains the request body according to the endpoint's body
// loader, records it on the http context, and parses it. It returns the (possibly updated)
// request carrying the parsed body. Returned errors do not carry CORS headers; the caller
// attaches them.
func handleRequestBody(
	endpoint *endpointPkg.Endpoint,
	request *http.Request,
	responseWriter http.ResponseWriter,
	requestHeader http.Header,
	httpContext *altshiftHttpTypes.HttpContext,
) (*http.Request, []byte, *muxTypesResponseError.ResponseError) {
	var expectedContentType string
	var maxBytes int64
	var bodyParser body_parser.BodyParser[any]

	emptyOption := body_setting.Optional
	if request.Method == http.MethodGet || request.Method == http.MethodHead || request.Method == http.MethodTrace || request.Method == http.MethodDelete {
		emptyOption = body_setting.Forbidden
	}

	bodyLoader := endpoint.BodyLoader
	if bodyLoader != nil {
		emptyOption = bodyLoader.Setting
		expectedContentType = bodyLoader.ContentType
		maxBytes = bodyLoader.MaxBytes
		bodyParser = bodyLoader.Parser
	}

	// Validate Content-Type (parse and match header value against accepted value)
	if expectedContentType != "" {
		if responseError := muxInternalMux.ValidateContentType(expectedContentType, requestHeader); responseError != nil {
			return request, nil, responseError
		}
	}

	if emptyOption == body_setting.Forbidden {
		request.Body = http.MaxBytesReader(responseWriter, request.Body, 0)
	} else if maxBytes > 0 {
		request.Body = http.MaxBytesReader(responseWriter, request.Body, maxBytes)
	}

	allowEmptyBody := emptyOption == body_setting.Optional || emptyOption == body_setting.Forbidden

	// Refuse a malformed Content-Length. A missing one is no refusal: a body may come without a length,
	// chunked or over HTTP/2, and is read all the same.
	if responseError := muxInternalMux.ValidateContentLength(requestHeader); responseError != nil {
		return request, nil, responseError
	}

	// Obtain the request body; whether an empty one is accepted is decided on what was read.
	requestBody, responseError := muxInternalMux.ObtainRequestBody(
		request.Context(),
		request.ContentLength,
		request.Body,
		maxBytes,
	)
	if responseError != nil {
		return request, nil, responseError
	}
	httpContext.RequestBody = requestBody

	if !allowEmptyBody && len(requestBody) == 0 {
		return request, nil, &muxTypesResponseError.ResponseError{
			ProblemDetail: problem_detail.New(
				http.StatusBadRequest,
				problem_detail_config.WithDetail("A body is expected."),
			),
		}
	}

	// Basic check to see if the request body conforms to the expected content type.
	switch expectedContentType {
	case "application/json":
		if !jsontext.Value(requestBody).IsValid() {
			return request, nil, &muxTypesResponseError.ResponseError{
				ProblemDetail: problem_detail.New(
					http.StatusBadRequest,
					problem_detail_config.WithDetail("Invalid JSON body."),
				),
			}
		}
	}

	// Parse the body. The explicit nil check lets the static analyzer prove non-nilness;
	// utils.IsNil additionally rejects a typed-nil parser.
	if bodyParser != nil && !utils.IsNil(bodyParser) {
		parsedBody, responseError := bodyParser.Parse(request, requestBody)
		if responseError != nil {
			return request, nil, responseError
		}

		request = request.WithContext(
			context.WithValue(request.Context(), utils2.ParsedRequestBodyContextKey, parsedBody),
		)
	}

	return request, requestBody, nil
}

// produceResponse builds the endpoint's response from its handler and/or static content and
// appends the Vary header. Returned errors do not carry CORS headers; the caller attaches them.
func produceResponse(
	endpoint *endpointPkg.Endpoint,
	request *http.Request,
	requestBody []byte,
	requestHeader http.Header,
) (*muxTypesResponse.Response, *muxTypesResponseError.ResponseError) {
	var handlerResponseHeaders []*muxTypesResponse.HeaderEntry
	var response *muxTypesResponse.Response
	var responseError *muxTypesResponseError.ResponseError

	// Respond with dynamic content via a handler.
	handler := endpoint.Handler
	if handler != nil {
		response, responseError = handler(request, requestBody)
		if responseError != nil {
			return nil, responseError
		}
		if response != nil {
			handlerResponseHeaders = response.Headers
		}
	}

	// A handler that produced a status of its own has answered the request. An endpoint can then
	// carry static content and still respond with something else when the occasion calls for it --
	// a redirect, say -- rather than having to choose between the two up front. A handler that
	// produced no status is taken to be contributing headers to the static content instead, which
	// is the arrangement further down.
	handlerAnswered := response != nil && response.StatusCode != 0

	// Respond with static content.
	staticContent := endpoint.StaticContent
	if staticContent != nil && !handlerAnswered {
		var isCached bool
		isCached, responseError = muxInternalMux.ObtainIsCached(staticContent, requestHeader)
		if responseError != nil {
			return nil, responseError
		}

		var acceptEncoding *altshiftHttpTypes.AcceptEncoding
		contentNegotiation, _ := request.Context().Value(muxContext.ContentNegotiationContextKey).(*altshiftHttpTypes.ContentNegotiation)
		if contentNegotiation != nil {
			acceptEncoding = contentNegotiation.AcceptEncoding
		}

		response, responseError = muxInternalMux.ObtainStaticContentResponse(
			staticContent,
			isCached,
			requestHeader,
			acceptEncoding,
		)
		if responseError != nil {
			return nil, responseError
		}

		// A body behind a session must not be handed to a shared cache. The
		// header is set where the content is built, which is before anything
		// knows whether the endpoint would end up gated, so it is answered for
		// here instead -- where whether a session is required is finally known.
		//
		// Downgraded only, never the other way. A service may have good reason
		// to keep a reachable body out of shared caches; none to put a gated one
		// in, and a mistake in that direction is not one the reader would see.
		if response != nil && !endpoint.Public {
			response.Headers = privateCacheControlHeaders(response.Headers)
		}
	}

	if response == nil {
		response = &muxTypesResponse.Response{}
	}

	// If both a handler and static content are specified, the handler response headers are added to the static content
	// response headers. When the handler answered, its response is already the one being returned,
	// headers and all.
	if handler != nil && staticContent != nil && !handlerAnswered {
		response.Headers = append(response.Headers, handlerResponseHeaders...)
	}

	if !endpoint.DisableFetchMetadata {
		response.Headers = append(
			response.Headers,
			&muxTypesResponse.HeaderEntry{
				Name:  "Vary",
				Value: "Sec-Fetch-Dest, Sec-Fetch-Mode, Sec-Fetch-Site",
			},
		)
	}

	return response, nil
}

// privateCacheControlHeaders returns the headers with any Cache-Control that
// says `public` saying `private` instead.
//
// The entries belong to the endpoint and are read by every request it serves,
// so the one that changes is replaced rather than written to: a shared header
// edited in place would race, and would outlast the request that did it.
func privateCacheControlHeaders(headers []*muxTypesResponse.HeaderEntry) []*muxTypesResponse.HeaderEntry {
	out := headers
	copied := false

	for i, header := range headers {
		if header == nil || !strings.EqualFold(header.Name, "Cache-Control") {
			continue
		}

		parsed, err := cache_control.Parse([]byte(header.Value))
		if err != nil || parsed == nil || !parsed.Public() {
			continue
		}

		if !copied {
			// Not slices.Clone: it answers nil for a nil slice, and the
			// assignment below would then be to nothing. The loop cannot be
			// running over a nil slice, but that is not something a reader --
			// or a checker -- should have to work out from here.
			cloned := make([]*muxTypesResponse.HeaderEntry, len(headers))
			copy(cloned, headers)
			out = cloned
			copied = true
		}

		parsed.SetVisibility(false)
		replacement := *header
		replacement.Value = parsed.String()
		out[i] = &replacement
	}

	return out
}

func (mux *Mux) ServeHTTP(originalResponseWriter http.ResponseWriter, request *http.Request) {
	mux.ServeHttpWithCallback(
		originalResponseWriter,
		request,
		func(request *http.Request, responseWriter *muxTypesResponseWriter.ResponseWriter) (*muxTypesResponse.Response, *muxTypesResponseError.ResponseError) {
			response, responseError := muxHandleRequest(mux, request, responseWriter)
			if responseError != nil && responseError.ProblemDetailConverter == nil {
				responseError.ProblemDetailConverter = mux.ProblemDetailConverter
			}

			if responseWriter != nil {
				responseWriter.DefaultHeaders = mux.DefaultHeaders
				responseWriter.DefaultDocumentHeaders = mux.DefaultDocumentHeaders
			}

			return response, responseError
		},
	)
}

// endpointProblem is one thing wrong with an endpoint taken by itself: the error Validate returns for
// it, and the sentence Add warns with.
type endpointProblem struct {
	err     error
	message string
}

// endpointProblems is what is wrong with endpoint as it is now. Add warns with it and Validate
// returns it, so the two cannot come to disagree about what an endpoint may look like.
func endpointProblems(endpoint *endpointPkg.Endpoint) []*endpointProblem {
	if endpoint == nil {
		return nil
	}

	var problems []*endpointProblem

	if endpoint.Method == "" {
		problems = append(
			problems,
			&endpointProblem{
				err:     fmt.Errorf("%w (path %q)", empty_error.New("endpoint method"), endpoint.Path),
				message: "Endpoint with empty method.",
			},
		)
	}

	if endpoint.Path == "" {
		problems = append(
			problems,
			&endpointProblem{
				err:     fmt.Errorf("%w (method %q)", empty_error.New("endpoint path"), endpoint.Method),
				message: "Endpoint with empty path.",
			},
		)
	}

	// Public and AuthenticationParser both say whether a session is needed,
	// and only the parser enforces it. They are told apart because they go
	// wrong in opposite ways.

	// Declared as needing a session, with nothing to require one: served to
	// anyone who asks.
	if !endpoint.Public && utils.IsNil(endpoint.AuthenticationParser) {
		problems = append(
			problems,
			&endpointProblem{
				err: fmt.Errorf("%w: %s %s", muxErrors.ErrEndpointWithoutAuthentication, endpoint.Method, endpoint.Path),
				message: fmt.Sprintf(
					"Non-public endpoint without authentication parser: %s %s.",
					endpoint.Method,
					endpoint.Path,
				),
			},
		)
	}

	// Requiring a session while declaring that it does not. The body is
	// safe -- the parser refuses it -- but everything that reads Public
	// rather than the parser is now wrong about it: the Cache-Control it
	// was generated with offers it to shared caches, and a generated client
	// will not send credentials. Nothing fails when it is served, which is
	// why it is worth saying out loud.
	if endpoint.Public && !utils.IsNil(endpoint.AuthenticationParser) {
		problems = append(
			problems,
			&endpointProblem{
				err: fmt.Errorf("%w: %s %s", muxErrors.ErrPublicEndpointWithAuthentication, endpoint.Method, endpoint.Path),
				message: fmt.Sprintf(
					"Public endpoint with an authentication parser: %s %s.",
					endpoint.Method,
					endpoint.Path,
				),
			},
		)
	}

	return problems
}

// Validate reports everything wrong with the endpoints the mux holds, joined into one error, or nil.
// Call it once, after the last Add and before the server starts, and refuse to start on an error.
//
// It is not Add that returns this, because Add cannot know it. An endpoint is a pointer, and what it
// points at may be changed after it was added -- its parser set later, or taken away -- so only the
// endpoints as they are when the service is about to serve them say what will be served.
//
// It refuses what Add warns about: an endpoint with no method or no path, one that is not public and
// has no authentication parser, which is served to anyone who asks, and one that is public and has
// one. It also refuses what Add passes over in silence: a nil endpoint, and an endpoint that replaced
// another of its path and method. To replace one on purpose, Delete it first.
func (mux *Mux) Validate() error {
	if mux == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("mux"))
	}

	var errs []error

	if mux.nilEndpoints != 0 {
		errs = append(errs, fmt.Errorf("%w (given to Add %d times)", nil_error.New("endpoint"), mux.nilEndpoints))
	}

	for _, key := range slices.SortedFunc(maps.Keys(mux.replaced), compareEndpointKeys) {
		errs = append(errs, fmt.Errorf("%w: %s %s", muxErrors.ErrEndpointReplaced, key.method, key.path))
	}

	for _, path := range slices.Sorted(maps.Keys(mux.EndpointMap)) {
		methodToEndpoint := mux.EndpointMap[path]
		for _, method := range slices.Sorted(maps.Keys(methodToEndpoint)) {
			endpoint := methodToEndpoint[method]
			// Only a map written to directly holds one: Add keeps them out.
			if endpoint == nil {
				errs = append(errs, fmt.Errorf("%w (%s %s)", nil_error.New("endpoint"), method, path))
				continue
			}

			for _, problem := range endpointProblems(endpoint) {
				errs = append(errs, problem.err)
			}
		}
	}

	return errors.Join(errs...)
}

func compareEndpointKeys(a endpointKey, b endpointKey) int {
	if byPath := strings.Compare(a.path, b.path); byPath != 0 {
		return byPath
	}
	return strings.Compare(a.method, b.method)
}

func (mux *Mux) Add(endpoints ...*endpointPkg.Endpoint) {
	if len(endpoints) == 0 {
		return
	}

	endpointMap := mux.EndpointMap
	if endpointMap == nil {
		endpointMap = make(map[string]map[string]*endpointPkg.Endpoint)
	}

	for _, endpoint := range endpoints {
		if endpoint == nil {
			mux.nilEndpoints++
			continue
		}

		// Said here as well as returned by Validate: a service that does not call Validate still
		// hears of it, as it did before there was one.
		for _, problem := range endpointProblems(endpoint) {
			slog.Warn(problem.message)
		}

		methodToEndpoint, ok := endpointMap[endpoint.Path]
		if !ok {
			methodToEndpoint = make(map[string]*endpointPkg.Endpoint)
			endpointMap[endpoint.Path] = methodToEndpoint
		}

		// The later endpoint is the one served, as it always was. That one was replaced is kept for
		// Validate, the map holding nothing of it: a guarded endpoint replaced by an unguarded one
		// of the same path and method looks, afterwards, like the unguarded one alone.
		method := strings.ToUpper(endpoint.Method)
		if existing, ok := methodToEndpoint[method]; ok && existing != endpoint {
			if mux.replaced == nil {
				mux.replaced = make(map[endpointKey]struct{})
			}
			mux.replaced[endpointKey{path: endpoint.Path, method: method}] = struct{}{}
		}

		methodToEndpoint[method] = endpoint
	}

	mux.EndpointMap = endpointMap
}

func (mux *Mux) Delete(endpoints ...*endpointPkg.Endpoint) {
	if len(endpoints) == 0 {
		return
	}

	endpointSpecificationMap := mux.EndpointMap
	if endpointSpecificationMap == nil {
		return
	}

	for _, endpoint := range endpoints {
		methodToEndpoint, ok := endpointSpecificationMap[endpoint.Path]
		if !ok {
			return
		}

		delete(methodToEndpoint, strings.ToUpper(endpoint.Method))
		// Taking an endpoint away first is how one is replaced on purpose.
		delete(mux.replaced, endpointKey{path: endpoint.Path, method: strings.ToUpper(endpoint.Method)})

		if len(methodToEndpoint) == 0 {
			delete(endpointSpecificationMap, endpoint.Path)
		}
	}
}

func (mux *Mux) Get(path string, method string) *endpointPkg.Endpoint {
	endpointMap := mux.EndpointMap
	if endpointMap == nil {
		return nil
	}

	methodToEndpoint, ok := endpointMap[path]
	if !ok || methodToEndpoint == nil {
		return nil
	}

	return methodToEndpoint[strings.ToUpper(method)]
}

func (mux *Mux) GetDocumentEndpointSpecifications() []*endpointPkg.Endpoint {
	var endpoints []*endpointPkg.Endpoint

	for _, methodMap := range mux.EndpointMap {
		for _, endpoint := range methodMap {
			staticContent := endpoint.StaticContent
			if staticContent == nil {
				continue
			}

			var isDocument bool
			for _, header := range staticContent.Headers {
				if header == nil {
					continue
				}

				if strings.EqualFold(header.Name, "content-type") && strings.EqualFold(header.Value, "text/html") {
					isDocument = true
					break
				}
			}

			if !isDocument {
				continue
			}

			endpoints = append(endpoints, endpoint)
		}
	}

	return endpoints
}

func (mux *Mux) DuplicateEndpointSpecification(endpoint *endpointPkg.Endpoint, routes ...string) error {
	if endpoint == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("endpoint"))
	}

	mux.Add(endpointPkg.Duplicate(endpoint, routes...)...)

	return nil
}

func (mux *Mux) GetContentSecurityPolicy() (*content_security_policy.ContentSecurityPolicy, error) {
	contentSecurityPolicyString := mux.DefaultDocumentHeaders[contentSecurityPolicyHeaderName]
	if contentSecurityPolicyString == "" {
		return nil, nil
	}

	csp, err := content_security_policy.Parse([]byte(contentSecurityPolicyString))
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}

	return csp, nil
}

func (mux *Mux) SetContentSecurityPolicy(csp *content_security_policy.ContentSecurityPolicy) error {
	defaultDocumentHeaders := mux.DefaultDocumentHeaders
	if defaultDocumentHeaders == nil {
		return altshiftErrors.NewWithTrace(nil_error.NewWithInstance("map", "default document headers"))
	}

	if csp == nil {
		defaultDocumentHeaders[contentSecurityPolicyHeaderName] = ""
	} else {
		defaultDocumentHeaders[contentSecurityPolicyHeaderName] = csp.String()
	}

	return nil
}

func New(endpoints ...*endpointPkg.Endpoint) *Mux {
	var mux Mux
	mux.DefaultHeaders = maps.Clone(muxTypesResponseWriter.DefaultHeaders)
	mux.DefaultDocumentHeaders = maps.Clone(muxTypesResponseWriter.DefaultDocumentHeaders)
	// Set on the mux alone, not on a vhost mux that fronts it: both call the callback, and a
	// request served through the two would otherwise be logged by each of them. Assigning the field
	// replaces it; assigning nil silences it.
	mux.DoneCallback = muxInternal.DefaultDoneCallback
	mux.Add(endpoints...)
	return &mux
}
