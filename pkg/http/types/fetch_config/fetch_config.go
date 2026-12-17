package fetch_config

import (
	"maps"
	"net/http"

	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config/retry_config"
)

type Option func(*Config)

const (
	DefaultMethod = "GET"
)

type Config struct {
	Method  string
	Headers map[string]string
	Body    []byte
	// SkipReadResponseBody hands the response body to the caller unread and unclosed; the caller must close it.
	// As with http.Client.Do, a response returned with an error has its body closed already.
	SkipReadResponseBody bool
	SkipErrorOnStatus    bool
	// MaxResponseBodySize bounds the bytes read from a response body; zero reads it whole, and it has no effect when the body is left unread.
	MaxResponseBodySize int64
	// Private marks an exchange whose content is not to be written anywhere it need not be: mail, files, secrets,
	// what was searched for. An error from it carries no value the JSON decoder quotes, and only its URL's scheme,
	// host and path: in its message the scheme and host alone, in the HTTP context attached to it no query. That
	// context has no body but a refusal's, the API's account of why, which the caller may read and which is marked
	// to be logged without bodies.
	Private     bool
	RetryConfig *retry_config.Config
	HttpClient  *http.Client
}

func New(options ...Option) *Config {
	config := &Config{
		Method:     DefaultMethod,
		HttpClient: http.DefaultClient,
	}

	for _, option := range options {
		if option != nil {
			option(config)
		}
	}

	return config
}

func WithMethod(method string) Option {
	return func(configuration *Config) {
		configuration.Method = method
	}
}

// WithHeaders merges the entries into the configuration's headers, overwriting
// existing values for the same names. Merging (rather than replacing the map)
// lets header options compose: a client's own header option (e.g. a content
// type) must not discard a caller's (e.g. an authorization).
func WithHeaders(headers map[string]string) Option {
	return func(configuration *Config) {
		if configuration.Headers == nil {
			configuration.Headers = make(map[string]string, len(headers))
		}
		maps.Copy(configuration.Headers, headers)
	}
}

func WithBody(body []byte) Option {
	return func(configuration *Config) {
		configuration.Body = body
	}
}

func WithSkipReadResponseBody(skipReadResponseBody bool) Option {
	return func(configuration *Config) {
		configuration.SkipReadResponseBody = skipReadResponseBody
	}
}

func WithSkipErrorOnStatus(skipErrorOnStatus bool) Option {
	return func(configuration *Config) {
		configuration.SkipErrorOnStatus = skipErrorOnStatus
	}
}

// WithMaxResponseBodySize makes a response whose body is larger than size bytes an error rather than reading it all.
func WithMaxResponseBodySize(size int64) Option {
	return func(configuration *Config) {
		configuration.MaxResponseBodySize = size
	}
}

// WithPrivate marks the exchange private; see Config.Private.
func WithPrivate(private bool) Option {
	return func(configuration *Config) {
		configuration.Private = private
	}
}

func WithRetryConfig(retryConfig *retry_config.Config) Option {
	return func(configuration *Config) {
		configuration.RetryConfig = retryConfig
	}
}

func WithHttpClient(httpClient *http.Client) Option {
	return func(configuration *Config) {
		configuration.HttpClient = httpClient
	}
}
