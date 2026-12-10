package url_allower

import (
	"errors"
	"net/http"
	"net/url"
	"testing"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/request_parser"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/request_parser/url_allower/url_allower_config"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
)

type stringURL string

func (s stringURL) URL() string { return string(s) }

func TestParse_Localhost(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		url            string
		allowLocalhost bool
		allowed        bool
	}{
		{name: "localhost", url: "http://localhost/path", allowLocalhost: true, allowed: true},
		{name: "localhost with port", url: "http://localhost:8080/", allowLocalhost: true, allowed: true},
		{name: "localhost subdomain", url: "http://app.localhost/", allowLocalhost: true, allowed: true},
		{name: "nested localhost subdomain", url: "http://a.b.localhost/", allowLocalhost: true, allowed: true},
		{name: "localhost subdomain not allowed", url: "http://app.localhost/", allowLocalhost: false, allowed: false},
		{name: "uppercase localhost", url: "http://LOCALHOST/", allowLocalhost: true, allowed: true},
		{name: "mixed-case localhost subdomain", url: "http://App.LocalHost/", allowLocalhost: true, allowed: true},
		{name: "allowed registered domain", url: "https://example.com/", allowLocalhost: true, allowed: true},
		{name: "uppercase allowed registered domain", url: "https://EXAMPLE.COM/", allowLocalhost: true, allowed: true},
		{name: "disallowed registered domain", url: "https://example.org/", allowLocalhost: true, allowed: false},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			parser := New[stringURL](
				request_parser.New(func(*http.Request) (stringURL, *response_error.ResponseError) {
					return stringURL(testCase.url), nil
				}),
				url_allower_config.WithAllowLocalhost(testCase.allowLocalhost),
				url_allower_config.WithAllowedRegisteredDomains([]string{"example.com"}),
			)

			_, responseError := parser.Parse(&http.Request{})
			if testCase.allowed && responseError != nil {
				t.Fatalf("expected url to be allowed, got error: %v", responseError)
			}
			if !testCase.allowed && responseError == nil {
				t.Fatal("expected url to be rejected, got no error")
			}
		})
	}
}

// The domain checks read only a URL's hostname, which a URL of any scheme can
// carry, so what is tested is that only a destination a browser loads as a page
// gets through to them.
func TestParse_Scheme(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		url            string
		allowLocalhost bool
		withoutDomains bool
		allowed        bool
	}{
		{name: "https on an allowed domain", url: "https://a.example.com/p", allowed: true},
		{name: "https written in capitals", url: "HTTPS://a.example.com/p", allowed: true},
		{name: "https on localhost in a local run", url: "https://localhost:8443/", allowLocalhost: true, allowed: true},
		{name: "http on localhost in a local run", url: "http://localhost:8080/", allowLocalhost: true, allowed: true},
		{name: "http on a localhost subdomain in a local run", url: "http://app.localhost/", allowLocalhost: true, allowed: true},
		{name: "http on an allowed domain", url: "http://a.example.com/"},
		{name: "http on an allowed domain in a local run", url: "http://a.example.com/", allowLocalhost: true},
		{name: "javascript with an allowed host", url: "javascript://a.example.com/%0aalert(1)"},
		{name: "javascript with localhost in a local run", url: "javascript://localhost/%0aalert(1)", allowLocalhost: true},
		{name: "an intent with an allowed host", url: "intent://a.example.com/#Intent;scheme=https;end"},
		{name: "an app scheme with an allowed host", url: "someapp://a.example.com/p"},
		{name: "ftp with an allowed host", url: "ftp://a.example.com/"},
		{name: "relative to the scheme", url: "//a.example.com/x"},
		{name: "javascript where no domain is configured", url: "javascript://a.example.org/%0aalert(1)", withoutDomains: true},
		{name: "https where no domain is configured", url: "https://a.example.org/", withoutDomains: true, allowed: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			options := []url_allower_config.Option{url_allower_config.WithAllowLocalhost(testCase.allowLocalhost)}
			if !testCase.withoutDomains {
				options = append(options, url_allower_config.WithAllowedRegisteredDomains([]string{"example.com"}))
			}

			parser := New[stringURL](urlParser(testCase.url), options...)

			parsedUrl, responseError := parser.Parse(&http.Request{})
			if testCase.allowed {
				if responseError != nil {
					t.Fatalf("expected %q to be allowed, got %#v", testCase.url, responseError)
				}
				if parsedUrl == nil {
					t.Fatalf("expected a parsed url for %q", testCase.url)
				}
				return
			}

			if responseError == nil {
				t.Fatalf("expected %q to be refused, got %v", testCase.url, parsedUrl)
			}
			if responseError.ProblemDetail == nil || responseError.ProblemDetail.Status != http.StatusBadRequest {
				t.Fatalf("expected a 400 for %q, got %#v", testCase.url, responseError)
			}
			if !errors.Is(responseError.ClientError, altshiftErrors.ErrValidationError) {
				t.Fatalf("expected a validation error for %q, got %v", testCase.url, responseError.ClientError)
			}
		})
	}
}

// A domain allowed with its subdomains allows the domain and every name under it, and nothing that
// merely ends in the same letters. It is what a service names where the hosts under a domain of its
// own come and go: a login whose tenants each have hosts of their own under one domain.
func TestParse_DomainsAndSubdomains(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		url     string
		allowed bool
	}{
		{name: "the domain itself", url: "https://tenants.example.com/", allowed: true},
		{name: "a name under it", url: "https://app.tenants.example.com/p", allowed: true},
		{name: "a name two levels under it", url: "https://dd.0123456789abcdef.tenants.example.com/p", allowed: true},
		{name: "a name under it in capitals", url: "https://APP.Tenants.EXAMPLE.com/", allowed: true},
		{name: "a name under it with a port", url: "https://app.tenants.example.com:8443/", allowed: true},
		{name: "an exact host beside it", url: "https://login.example.com/", allowed: true},
		{name: "a name under the exact host", url: "https://a.login.example.com/"},
		{name: "the registered domain above it", url: "https://example.com/"},
		{name: "a sibling of it", url: "https://status.example.com/"},
		{name: "a name that merely ends in its letters", url: "https://eviltenants.example.com/"},
		{name: "the domain as a label of another", url: "https://tenants.example.com.example.org/"},
		{name: "another site", url: "https://example.org/"},
		{name: "a name under it over http", url: "http://app.tenants.example.com/"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			parser := New[stringURL](
				urlParser(testCase.url),
				url_allower_config.WithAllowedDomains([]string{"login.example.com"}),
				url_allower_config.WithAllowedDomainsAndSubdomains([]string{"Tenants.Example.com"}),
			)

			_, responseError := parser.Parse(&http.Request{})
			if testCase.allowed && responseError != nil {
				t.Fatalf("expected %q to be allowed, got %#v", testCase.url, responseError)
			}
			if !testCase.allowed && (responseError == nil || responseError.ProblemDetail == nil || responseError.ProblemDetail.Status != http.StatusBadRequest) {
				t.Fatalf("expected %q to be refused with a 400, got %#v", testCase.url, responseError)
			}
		})
	}
}

// A config naming only domains with their subdomains is a config naming domains: it does not fall
// back to allowing every host, as one naming no domains at all does.
func TestParse_OnlyDomainsAndSubdomains(t *testing.T) {
	t.Parallel()

	parser := New[stringURL](
		urlParser("https://example.org/"),
		url_allower_config.WithAllowedDomainsAndSubdomains([]string{"tenants.example.com"}),
	)
	if _, responseError := parser.Parse(&http.Request{}); responseError == nil {
		t.Fatal("expected a host outside the only domain named to be refused")
	}
}

// Validate is the check Parse makes, for a URL a caller has already: allowed is no response error,
// and anything else the same refusal Parse gives.
func TestValidate(t *testing.T) {
	t.Parallel()

	config := url_allower_config.New(url_allower_config.WithAllowedDomainsAndSubdomains([]string{"tenants.example.com"}))
	// Domains with an "i" in them, which a dotted capital I lower-cases to.
	sitesConfig := url_allower_config.New(
		url_allower_config.WithAllowedDomains([]string{"login.sites.example.com"}),
		url_allower_config.WithAllowedDomainsAndSubdomains([]string{"sites.example.com"}),
	)
	registeredConfig := url_allower_config.New(url_allower_config.WithAllowedRegisteredDomains([]string{"example.com"}))

	testCases := []struct {
		name        string
		url         *url.URL
		config      *url_allower_config.Config
		allowed     bool
		serverError bool
	}{
		{name: "allowed", url: &url.URL{Scheme: "https", Host: "app.tenants.example.com"}, config: config, allowed: true},
		{name: "another host", url: &url.URL{Scheme: "https", Host: "example.org"}, config: config},
		{name: "plain http", url: &url.URL{Scheme: "http", Host: "app.tenants.example.com"}, config: config},
		{name: "allowed by name", url: &url.URL{Scheme: "https", Host: "login.sites.example.com"}, config: sitesConfig, allowed: true},
		{name: "allowed under a domain", url: &url.URL{Scheme: "https", Host: "app.sites.example.com"}, config: sitesConfig, allowed: true},
		{name: "allowed in the registered domain", url: &url.URL{Scheme: "https", Host: "app.example.com"}, config: registeredConfig, allowed: true},
		{name: "a dotted capital i, by name", url: mustParse(t, "https://login.s%C4%B0tes.example.com/"), config: sitesConfig},
		{name: "a dotted capital i, under a domain", url: mustParse(t, "https://app.s%C4%B0tes.example.com/"), config: sitesConfig},
		{name: "a dotted capital i, in the registered domain", url: mustParse(t, "https://app.exampl%C4%B0.com/"), config: registeredConfig},
		{name: "a fullwidth solidus", url: mustParse(t, "https://evil.example%EF%BC%8F.app.tenants.example.com/"), config: config},
		{name: "a quote", url: &url.URL{Scheme: "https", Host: "evil\".app.tenants.example.com"}, config: config},
		{name: "a root dot", url: mustParse(t, "https://app.tenants.example.com./"), config: config},
		{name: "credentials", url: mustParse(t, "https://user:pw@app.tenants.example.com/"), config: config},
		{name: "an opaque part", url: &url.URL{Scheme: "https", Host: "app.tenants.example.com", Opaque: "//example.org/"}, config: config},
		{name: "no host", url: mustParse(t, "https:///path"), config: config},
		{name: "no url", config: config, serverError: true},
		{name: "no config", url: &url.URL{Scheme: "https", Host: "app.tenants.example.com"}, serverError: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			responseError := Validate(testCase.url, testCase.config)
			switch {
			case testCase.allowed:
				if responseError != nil {
					t.Fatalf("expected allowed, got %#v", responseError)
				}
			case testCase.serverError:
				if responseError == nil || responseError.ServerError == nil {
					t.Fatalf("expected a server error, got %#v", responseError)
				}
			default:
				if responseError == nil || responseError.ProblemDetail == nil || responseError.ProblemDetail.Status != http.StatusBadRequest {
					t.Fatalf("expected a 400, got %#v", responseError)
				}
			}
		})
	}
}

func mustParse(t *testing.T, value string) *url.URL {
	t.Helper()

	parsedUrl, err := url.Parse(value)
	if err != nil {
		t.Fatalf("url parse %q: %v", value, err)
	}
	return parsedUrl
}
