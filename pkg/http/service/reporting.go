package service

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	altshiftContext "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	altshiftMux "github.com/altshiftab/utils_go/pkg/http/mux"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/body_loader"
	bodyParserAdapter "github.com/altshiftab/utils_go/pkg/http/mux/types/body_parser/adapter"
	jsonSchemaBodyParser "github.com/altshiftab/utils_go/pkg/http/mux/types/body_parser/json_schema_body_parser"
	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	muxUtils "github.com/altshiftab/utils_go/pkg/http/mux/utils"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	"github.com/altshiftab/utils_go/pkg/http/types/content_security_policy"
	"github.com/altshiftab/utils_go/pkg/http/types/integrity_policy"
	"github.com/altshiftab/utils_go/pkg/http/types/js_error_report"
	"github.com/altshiftab/utils_go/pkg/http/types/reporting_api"
	altshiftJson "github.com/altshiftab/utils_go/pkg/json"
	altshiftLog "github.com/altshiftab/utils_go/pkg/log"
	"github.com/altshiftab/utils_go/pkg/schema"
	"github.com/altshiftab/utils_go/pkg/utils"
)

// The paths the browser, and a page's own JavaScript, post their reports to. They are under the API
// prefix a robots.txt keeps crawlers out of, none of them being a document.
const (
	CspReportToPath              = "/api/report/csp-report-to"
	CspReportUriPath             = "/api/report/csp-report-uri"
	IntegrityPath                = "/api/report/integrity-endpoint"
	ConnectionAllowlistPath      = "/api/report/connection-allowlist-endpoint"
	JsErrorPath                  = "/api/report/error"
	JsUnhandledRejectionPath     = "/api/report/unhandled-rejection"
	reportingEndpointsHeaderName = "Reporting-Endpoints"
	integrityPolicyHeaderName    = "Integrity-Policy"
	// integrityPolicyReportOnlyHeaderName says what the enforcing header would have blocked,
	// without blocking it.
	integrityPolicyReportOnlyHeaderName = "Integrity-Policy-Report-Only"
	cspReportToEndpointName             = "csp-report-to"
	integrityEndpointName               = "integrity-endpoint"
	connectionAllowlistEndpointName     = "connection-allowlist-endpoint"
)

// maxReportBytes bounds a report body. A report is a small object describing one thing a browser
// blocked; anything larger is not one.
const maxReportBytes = 8192

// httpContextFromRequest retrieves the mux's http context, which the reports are attached to so
// that they are logged with what is known about the request that carried them. A report that
// arrives without one is still worth logging, so a failure is reported rather than returned.
func httpContextFromRequest(request *http.Request) *altshiftHttpTypes.HttpContext {
	ctx := request.Context()

	httpContext, err := utils.GetNonZeroContextValue[*altshiftHttpTypes.HttpContext](
		ctx,
		altshiftMux.MuxHttpContextContextKey,
	)
	if err != nil {
		slog.ErrorContext(
			altshiftContext.WithError(ctx, fmt.Errorf("get non-zero context value: %w", err)),
			"An error occurred when retrieving the mux http context.",
		)
	}

	return httpContext
}

// reportingFromHttpContext returns the http context's reporting, making it where it has none.
func reportingFromHttpContext(httpContext *altshiftHttpTypes.HttpContext) *schema.HttpReporting {
	if httpContext == nil {
		return nil
	}

	if httpContext.Reporting == nil {
		httpContext.Reporting = &schema.HttpReporting{}
	}

	return httpContext.Reporting
}

// messageFromReports is what a batch of reports is logged as: what the single report says, where
// there is one, and how many there were otherwise.
func messageFromReports[T interface{ Message() string }](
	reports []*reporting_api.Report[T],
	singular string,
	plural string,
) string {
	if len(reports) != 1 {
		return plural
	}

	if report := reports[0]; report != nil {
		var zero T
		if reportBody := report.Body; any(reportBody) != any(zero) {
			if message := reportBody.Message(); message != "" {
				return message
			}
		}
	}

	return singular
}

// patchReportingHeaders asks the browser to report what it blocks on the service's documents: the
// content security policy violations, through both the reporting endpoint the current
// specification defines and the report-uri the previous one did, and the integrity violations.
//
// report-uri is deprecated, and kept: it is the only way Firefox and Safari report a violation at
// all, neither having implemented the reporting endpoints that replaced it.
//
// The endpoint connection allowlist violations go to is declared only where the service has an
// allowlist to violate.
func patchReportingHeaders(mux *altshiftMux.Mux, integrityPolicyEnforced bool, connectionAllowlist bool) error {
	if mux == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("mux"))
	}

	defaultDocumentHeaders := mux.DefaultDocumentHeaders
	if defaultDocumentHeaders == nil {
		return altshiftErrors.NewWithTrace(nil_error.NewWithInstance("map", "default document headers"))
	}

	reportingEndpoints := fmt.Sprintf(
		"%s=\"%s\", %s=\"%s\"",
		cspReportToEndpointName,
		CspReportToPath,
		integrityEndpointName,
		IntegrityPath,
	)
	if connectionAllowlist {
		reportingEndpoints += fmt.Sprintf(", %s=\"%s\"", connectionAllowlistEndpointName, ConnectionAllowlistPath)
	}
	defaultDocumentHeaders[reportingEndpointsHeaderName] = reportingEndpoints

	err := patchContentSecurityPolicy(
		mux,
		func(csp *content_security_policy.ContentSecurityPolicy) error {
			if reportToDirective := csp.GetReportTo(); reportToDirective != nil {
				reportToDirective.Token = cspReportToEndpointName
			} else {
				csp.Directives = append(
					csp.Directives,
					&content_security_policy.ReportToDirective{Token: cspReportToEndpointName},
				)
			}

			if reportUriDirective := csp.GetReportUri(); reportUriDirective != nil {
				if !slices.Contains(reportUriDirective.UriReferences, CspReportUriPath) {
					reportUriDirective.UriReferences = append(reportUriDirective.UriReferences, CspReportUriPath)
				}
			} else {
				csp.Directives = append(
					csp.Directives,
					&content_security_policy.ReportUriDirective{UriReferences: []string{CspReportUriPath}},
				)
			}

			return nil
		},
	)
	if err != nil {
		return fmt.Errorf("patch content security policy: %w", err)
	}

	// Enforcing the policy is a bet that every browser reaching the service attaches the integrity
	// metadata a document gives it. A browser that loses it instead blocks the scripts and renders
	// nothing, which is why saying so is a decision a service makes rather than one made for it.
	integrityPolicyName := integrityPolicyReportOnlyHeaderName
	if integrityPolicyEnforced {
		integrityPolicyName = integrityPolicyHeaderName
	}

	defaultDocumentHeaders[integrityPolicyName] = fmt.Sprintf(
		"blocked-destinations=(script), endpoints=(%s)",
		integrityEndpointName,
	)

	return nil
}

// reportsEndpoint serves what a browser posts through the Reporting API: a batch of reports, which
// is attached to what is known about the request carrying them and then logged.
func reportsEndpoint[T interface{ Message() string }](
	path string,
	attach func(*schema.HttpReporting, []*reporting_api.Report[T]),
	singular string,
	plural string,
	reason string,
	action string,
) (*endpointPkg.Endpoint, error) {
	bodyParser, err := jsonSchemaBodyParser.New[[]*reporting_api.Report[T]]()
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("json schema body parser new: %w", err), path)
	}

	return &endpointPkg.Endpoint{
		Public: true,
		Path:   path,
		Method: http.MethodPost,
		BodyLoader: &body_loader.Loader{
			ContentType: "application/reports+json",
			MaxBytes:    maxReportBytes,
			Parser:      bodyParserAdapter.New(bodyParser),
		},
		Handler: func(request *http.Request, _ []byte) (*response.Response, *response_error.ResponseError) {
			ctx := request.Context()

			reports, err := muxUtils.GetParsedRequestBody[[]*reporting_api.Report[T]](ctx)
			if err != nil {
				return nil, &response_error.ResponseError{
					ServerError: altshiftErrors.New(fmt.Errorf("get parsed request body: %w", err)),
				}
			}

			httpContext := httpContextFromRequest(request)
			if reporting := reportingFromHttpContext(httpContext); reporting != nil && attach != nil {
				attach(reporting, reports)
			}

			slog.WarnContext(
				altshiftHttpContext.WithHttpContextValue(ctx, httpContext),
				messageFromReports(reports, singular, plural),
				slog.Group(
					"event",
					slog.String("reason", reason),
					slog.String("action", action),
				),
			)

			return nil, nil
		},
	}, nil
}

func cspReportToEndpoint() (*endpointPkg.Endpoint, error) {
	return reportsEndpoint(
		CspReportToPath,
		func(reporting *schema.HttpReporting, reports []*reporting_api.Report[*content_security_policy.CSPViolationReportBody]) {
			reporting.CspViolations = reports
		},
		"A CSP violation was reported.",
		"Multiple CSP violations were reported.",
		"CSP violations were reported.",
		"log_csp_violations",
	)
}

func cspReportUriEndpoint() (*endpointPkg.Endpoint, error) {
	bodyParser, err := jsonSchemaBodyParser.New[*content_security_policy.ReportEnvelope]()
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("json schema body parser new: %w", err))
	}

	return &endpointPkg.Endpoint{
		Public: true,
		Path:   CspReportUriPath,
		Method: http.MethodPost,
		BodyLoader: &body_loader.Loader{
			ContentType: "application/csp-report",
			MaxBytes:    maxReportBytes,
			Parser:      bodyParserAdapter.New(bodyParser),
		},
		Handler: func(request *http.Request, _ []byte) (*response.Response, *response_error.ResponseError) {
			ctx := request.Context()

			report, responseError := muxUtils.GetServerNonZeroParsedRequestBody[*content_security_policy.ReportEnvelope](ctx)
			if responseError != nil {
				return nil, responseError
			}

			httpContext := httpContextFromRequest(request)
			if reporting := reportingFromHttpContext(httpContext); reporting != nil {
				reporting.CspReport = report
			}

			slog.WarnContext(
				altshiftHttpContext.WithHttpContextValue(ctx, httpContext),
				report.Message(),
				slog.Group(
					"event",
					slog.String("reason", "A CSP violation was reported."),
					slog.String("action", "log_csp_report"),
				),
			)

			return nil, nil
		},
	}, nil
}

func integrityEndpoint() (*endpointPkg.Endpoint, error) {
	return reportsEndpoint(
		IntegrityPath,
		func(reporting *schema.HttpReporting, reports []*reporting_api.Report[*integrity_policy.IntegrityViolationReportBody]) {
			reporting.IntegrityViolations = reports
		},
		"An integrity violation was reported.",
		"Multiple integrity violations were reported.",
		"Integrity violations were reported.",
		"log_integrity_violations",
	)
}

// withoutQuery is the address with its query and its fragment left off.
func withoutQuery(address string) string {
	if index := strings.IndexAny(address, "?#"); index >= 0 {
		return address[:index]
	}

	return address
}

// connectionAllowlistEndpoint collects the connections an allowlist did not allow.
//
// Of the connection a report names, the query is dropped before anything is logged. Which server
// and which path is what says whether the allowlist lacks something; the query says nothing of
// that, and is where a connection carries what is not for a log. A sign-in refused for its
// redirects is reported with the code it was answered with there, and a page made to leak what it
// holds -- the very thing an allowlist is there to refuse -- writes it there. No service can name
// such addresses beforehand to have them masked, being by their nature the ones it did not expect.
func connectionAllowlistEndpoint() (*endpointPkg.Endpoint, error) {
	return reportsEndpoint(
		ConnectionAllowlistPath,
		func(reporting *schema.HttpReporting, reports []*reporting_api.Report[*connection_allowlist.ConnectionAllowlistViolationReportBody]) {
			// Changed in place: the reports were read from this request's body and are no one else's,
			// and what is logged of them below is written from these same reports.
			for _, report := range reports {
				if report != nil && report.Body != nil {
					report.Body.Connection = withoutQuery(report.Body.Connection)
				}
			}

			reporting.ConnectionAllowlistViolations = reports
		},
		"A connection allowlist violation was reported.",
		"Multiple connection allowlist violations were reported.",
		"Connection allowlist violations were reported.",
		"log_connection_allowlist_violations",
	)
}

// patchConnectionAllowlist says which servers the service's documents may connect to, in the
// header a browser enforces or in the one it only reports against.
//
// Where the service collects reports, violations are reported to it, whatever endpoint the
// allowlist names: the service declares its own endpoints and no others, and a browser reports
// nothing to a name that is not declared. The allowlist is copied rather than changed, being the
// caller's.
func patchConnectionAllowlist(
	mux *altshiftMux.Mux,
	allowlist *connection_allowlist.ConnectionAllowlist,
	enforced bool,
	reporting bool,
) error {
	if mux == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("mux"))
	}
	if allowlist == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("connection allowlist"))
	}

	defaultDocumentHeaders := mux.DefaultDocumentHeaders
	if defaultDocumentHeaders == nil {
		return altshiftErrors.NewWithTrace(nil_error.NewWithInstance("map", "default document headers"))
	}

	patchedAllowlist := *allowlist
	if reporting {
		patchedAllowlist.ReportTo = connectionAllowlistEndpointName
	}

	value, err := patchedAllowlist.Serialize()
	if err != nil {
		return altshiftErrors.New(fmt.Errorf("connection allowlist serialize: %w", err), patchedAllowlist)
	}

	headerName := connection_allowlist.ReportOnlyHeaderName
	if enforced {
		headerName = connection_allowlist.HeaderName
	}
	defaultDocumentHeaders[headerName] = value

	return nil
}

// logJsError logs what a page's own JavaScript reported, as an error the way the schema records
// one rather than as the body it arrived as.
func logJsError(
	request *http.Request,
	errorDetails *js_error_report.ErrorDetails,
	errorType string,
	message string,
	reason string,
	action string,
) {
	ctx := request.Context()

	schemaError := &schema.Error{Type: errorType}
	if errorDetails != nil {
		schemaError.Message = errorDetails.Message
		schemaError.StackTrace = errorDetails.Stack
		if errorDetails.Code != 0 {
			schemaError.Code = strconv.Itoa(errorDetails.Code)
		}
	}

	errorMap, err := altshiftJson.ObjectToMap(schemaError)
	if err != nil {
		slog.ErrorContext(
			altshiftContext.WithError(ctx, fmt.Errorf("object to map: %w", err)),
			"An error occurred when converting the schema error to a map.",
		)
	}

	slog.WarnContext(
		altshiftHttpContext.WithHttpContextValue(ctx, httpContextFromRequest(request)),
		message,
		slog.Group("error", altshiftLog.AttrsFromMap(errorMap)...),
		slog.Group(
			"event",
			slog.String("reason", reason),
			slog.String("action", action),
		),
	)
}

func jsErrorEndpoint() (*endpointPkg.Endpoint, error) {
	bodyParser, err := jsonSchemaBodyParser.New[*js_error_report.ErrorBody]()
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("json schema body parser new: %w", err))
	}

	return &endpointPkg.Endpoint{
		Public: true,
		Path:   JsErrorPath,
		Method: http.MethodPost,
		BodyLoader: &body_loader.Loader{
			ContentType: "application/json",
			MaxBytes:    maxReportBytes,
			Parser:      bodyParserAdapter.New(bodyParser),
		},
		Handler: func(request *http.Request, _ []byte) (*response.Response, *response_error.ResponseError) {
			body, responseError := muxUtils.GetServerNonZeroParsedRequestBody[*js_error_report.ErrorBody](request.Context())
			if responseError != nil {
				return nil, responseError
			}

			message := body.Message
			if message == "" {
				message = "A JavaScript error was reported."
			}

			logJsError(
				request,
				body.Error,
				body.Type,
				message,
				"A JavaScript error was reported.",
				"log_js_error",
			)

			return nil, nil
		},
	}, nil
}

func jsUnhandledRejectionEndpoint() (*endpointPkg.Endpoint, error) {
	bodyParser, err := jsonSchemaBodyParser.New[*js_error_report.BaseErrorBody]()
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("json schema body parser new: %w", err))
	}

	return &endpointPkg.Endpoint{
		Public: true,
		Path:   JsUnhandledRejectionPath,
		Method: http.MethodPost,
		BodyLoader: &body_loader.Loader{
			ContentType: "application/json",
			MaxBytes:    maxReportBytes,
			Parser:      bodyParserAdapter.New(bodyParser),
		},
		Handler: func(request *http.Request, _ []byte) (*response.Response, *response_error.ResponseError) {
			body, responseError := muxUtils.GetServerNonZeroParsedRequestBody[*js_error_report.BaseErrorBody](request.Context())
			if responseError != nil {
				return nil, responseError
			}

			message := "A JavaScript unhandled rejection was reported."
			if errorDetails := body.Error; errorDetails != nil && errorDetails.Message != "" {
				message = errorDetails.Message
			}

			logJsError(
				request,
				body.Error,
				body.Type,
				message,
				"A JavaScript unhandled rejection was reported.",
				"log_js_unhandled_rejection",
			)

			return nil, nil
		},
	}, nil
}

// patchReporting asks the browser to report what it blocks, and serves the endpoints the reports go
// to -- the browser's own, and the ones a page's JavaScript posts its errors to.
func patchReporting(mux *altshiftMux.Mux, integrityPolicyEnforced bool, connectionAllowlist bool) error {
	if mux == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("mux"))
	}

	if err := patchReportingHeaders(mux, integrityPolicyEnforced, connectionAllowlist); err != nil {
		return fmt.Errorf("patch reporting headers: %w", err)
	}

	makeEndpoints := []func() (*endpointPkg.Endpoint, error){
		cspReportToEndpoint,
		cspReportUriEndpoint,
		integrityEndpoint,
		jsErrorEndpoint,
		jsUnhandledRejectionEndpoint,
	}
	if connectionAllowlist {
		makeEndpoints = append(makeEndpoints, connectionAllowlistEndpoint)
	}

	endpoints := make([]*endpointPkg.Endpoint, 0, len(makeEndpoints))
	for _, makeEndpoint := range makeEndpoints {
		endpoint, err := makeEndpoint()
		if err != nil {
			return fmt.Errorf("make endpoint: %w", err)
		}
		if endpoint == nil {
			return altshiftErrors.NewWithTrace(nil_error.New("endpoint"))
		}

		endpoints = append(endpoints, endpoint)
	}

	if err := addOwn(mux, endpoints...); err != nil {
		return err
	}

	return nil
}
