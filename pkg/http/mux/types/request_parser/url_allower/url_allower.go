package url_allower

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/mismatch_error"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/request_parser"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/request_parser/url_allower/url_allower_config"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	"github.com/altshiftab/utils_go/pkg/http/types/problem_detail"
	"github.com/altshiftab/utils_go/pkg/http/types/problem_detail/problem_detail_config"
	"github.com/altshiftab/utils_go/pkg/interfaces/urler"
	altshiftNet "github.com/altshiftab/utils_go/pkg/net"
	"github.com/altshiftab/utils_go/pkg/net/types/domain_parts"
	"github.com/altshiftab/utils_go/pkg/utils"
)

type Parser[T urler.StringURLer] struct {
	request_parser.RequestParser[T]
	Config *url_allower_config.Config
}

func (p *Parser[T]) Parse(request *http.Request) (*url.URL, *response_error.ResponseError) {
	requestParser := p.RequestParser
	if utils.IsNil(requestParser) {
		return nil, &response_error.ResponseError{ServerError: altshiftErrors.NewWithTrace(nil_error.New("request parser"))}
	}

	result, responseError := requestParser.Parse(request)
	if responseError != nil {
		return nil, responseError
	}
	if utils.IsNil(result) {
		return nil, &response_error.ResponseError{ServerError: altshiftErrors.NewWithTrace(nil_error.New("string urler"))}
	}

	urlString := result.URL()
	if urlString == "" {
		return nil, &response_error.ResponseError{
			ProblemDetail: problem_detail.New(http.StatusBadRequest, problem_detail_config.WithDetail("Empty url.")),
		}
	}

	parsedUrl, err := url.Parse(urlString)
	if err != nil {
		return nil, &response_error.ResponseError{
			ProblemDetail: problem_detail.New(http.StatusBadRequest, problem_detail_config.WithDetail("Malformed url.")),
			ClientError:   altshiftErrors.NewWithTrace(fmt.Errorf("url parse: %w", err), urlString),
		}
	}

	if responseError := Validate(parsedUrl, p.Config); responseError != nil {
		return nil, responseError
	}

	return parsedUrl, nil
}

// Validate holds a parsed URL to the config: an https URL, or an http one on localhost where the
// config allows localhost, whose host is an ASCII host name the config allows, with no credentials
// and no opaque part. A config naming no domains of any kind allows every host name. It is what Parse holds the URL it reads to, for a caller that has the URL
// some other way, or answers a URL that is not allowed otherwise than with Parse's 400.
func Validate(parsedUrl *url.URL, config *url_allower_config.Config) *response_error.ResponseError {
	if parsedUrl == nil {
		return &response_error.ResponseError{ServerError: altshiftErrors.NewWithTrace(nil_error.New("url"))}
	}
	if config == nil {
		return &response_error.ResponseError{
			ServerError: altshiftErrors.NewWithTrace(nil_error.New("url processor config")),
		}
	}
	urlString := parsedUrl.String()

	// The host checked below is what the URL is sent to only where nothing else in it names
	// another: an opaque part is written out in place of the host, and credentials before it are
	// read differently by different parsers, and are no part of a destination in any case.
	if parsedUrl.Opaque != "" || parsedUrl.User != nil {
		return &response_error.ResponseError{
			ProblemDetail: problem_detail.New(
				http.StatusBadRequest,
				problem_detail_config.WithDetail("The url must name its host and nothing before it."),
			),
			ClientError: altshiftErrors.NewWithTrace(
				fmt.Errorf("%w: url with an opaque part or credentials", altshiftErrors.ErrValidationError),
				urlString,
			),
		}
	}

	// A host is compared only once it is known to be an ASCII host name. Lower-casing one that is
	// not maps some letters onto ASCII ones -- "sİgnals" becomes "signals" -- where a browser sent
	// to it resolves the Punycode of the original, another domain; and other characters a parser
	// takes in a host (a fullwidth solidus, a quote) make it no name a browser would go to.
	hostname := parsedUrl.Hostname()
	if !altshiftNet.IsHostName(hostname) {
		return &response_error.ResponseError{
			ProblemDetail: problem_detail.New(
				http.StatusBadRequest,
				problem_detail_config.WithDetail("Malformed url hostname; not a host name."),
			),
			ClientError: altshiftErrors.NewWithTrace(
				fmt.Errorf("%w: url hostname %q", altshiftErrors.ErrValidationError, hostname),
				urlString,
			),
		}
	}

	// Hostnames are case-insensitive; normalize before any comparison.
	parsedUrlHostname := strings.ToLower(hostname)

	// localhost and any *.localhost subdomain (RFC 6761) resolve to loopback; when
	// configured to allow localhost, let them through without domain validation.
	isAllowedLocalhost := config.AllowLocalhost && altshiftNet.IsLocalhost(parsedUrlHostname)

	// The domain checks below read only the hostname, and a URL of any scheme
	// can carry one: a javascript: URL written with an authority names an
	// allowed host and runs as script where it is navigated to, and an app's
	// own scheme hands the URL to whatever registered it. So a destination is
	// https, or http where it is the machine's own and a local run allows that.
	// A URL with no scheme at all -- one written relative to a scheme, say --
	// is resolved against the page it ends up on, which is not this check's to
	// know.
	switch scheme := parsedUrl.Scheme; {
	case strings.EqualFold(scheme, "https"):
	case strings.EqualFold(scheme, "http") && isAllowedLocalhost:
	default:
		return &response_error.ResponseError{
			ProblemDetail: problem_detail.New(
				http.StatusBadRequest,
				problem_detail_config.WithDetail("The url scheme is not allowed."),
			),
			ClientError: altshiftErrors.NewWithTrace(
				fmt.Errorf("%w: url scheme %q", altshiftErrors.ErrValidationError, scheme),
				urlString,
			),
		}
	}

	if !isAllowedLocalhost {
		domainParts := domain_parts.New(parsedUrlHostname)
		if domainParts == nil {
			return &response_error.ResponseError{
				ProblemDetail: problem_detail.New(
					http.StatusBadRequest,
					problem_detail_config.WithDetail("Malformed url hostname; not a domain."),
				),
				ClientError: altshiftErrors.NewWithTrace(nil_error.New("domain breakdown")),
			}
		}

		if len(config.AllowedDomains) > 0 || len(config.AllowedRegisteredDomains) > 0 || len(config.AllowedDomainsAndSubdomains) > 0 {
			var allowed bool

			registeredDomain := domainParts.RegisteredDomain
			for _, domain := range config.AllowedRegisteredDomains {
				if domain == registeredDomain {
					allowed = true
					break
				}
			}

			if !allowed {
				for _, domain := range config.AllowedDomains {
					if domain == parsedUrlHostname {
						allowed = true
						break
					}
				}
			}

			if !allowed {
				for _, domain := range config.AllowedDomainsAndSubdomains {
					domain = strings.ToLower(domain)
					if domain != "" && (parsedUrlHostname == domain || strings.HasSuffix(parsedUrlHostname, "."+domain)) {
						allowed = true
						break
					}
				}
			}

			if !allowed {
				return &response_error.ResponseError{
					ClientError: mismatch_error.New(
						"redirect",
						config.AllowedRegisteredDomains,
						registeredDomain,
						config.AllowedDomains,
						config.AllowedDomainsAndSubdomains,
						parsedUrlHostname,
					),
					ProblemDetail: problem_detail.New(
						http.StatusBadRequest,
						problem_detail_config.WithDetail("The url hostname does not match any allowed domain."),
					),
				}
			}
		}
	}

	return nil
}

func New[T urler.StringURLer](requestParser request_parser.RequestParser[T], options ...url_allower_config.Option) *Parser[T] {
	return &Parser[T]{
		RequestParser: requestParser,
		Config:        url_allower_config.New(options...),
	}
}
