package log

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"testing"

	context2 "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

// TestErrorContextExtractorNamesOnce logs errors of every kind of context through a context handler
// that hands its record straight to a JSON handler, as a service that builds its logger so does, and
// decodes the line as JSON that names a member twice is refused. The log store refuses such a line
// too, or keeps one of the two; error is written once, with its context and its causes inside it.
func TestErrorContextExtractorNamesOnce(t *testing.T) {
	t.Parallel()

	certificate := &x509.Certificate{Subject: pkix.Name{CommonName: "example.org"}, Issuer: pkix.Name{CommonName: "Example CA"}}
	server := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 443}

	requestContext := context.WithValue(context.Background(), ctxKey, "https://example.com/full")
	// requestExtractor writes what an HTTP context extractor writes of a request: under names the
	// extractor itself writes context under too.
	requestExtractor := ContextExtractorFunction(func(ctx context.Context, record *slog.Record) error {
		if full, ok := ctx.Value(ctxKey).(string); ok {
			record.Add(
				slog.Group("url", slog.String("full", full)),
				slog.Group("http", slog.Group("request", slog.String("id", "r1"))),
			)
		}
		return nil
	})

	testCases := []struct {
		name string
		err  error
		// want are the values at the dotted paths of the line.
		want map[string]any
	}{
		{
			name: "a file",
			err: altshiftErrors.New(fmt.Errorf("read token file: %w", &fs.PathError{
				Op: "open", Path: "/nonexistent", Err: fs.ErrNotExist,
			})),
			want: map[string]any{
				"error.message":             "read token file: open /nonexistent: file does not exist",
				"error.context.file.path":   "/nonexistent",
				"error.cause.type":          "*fs.PathError",
				"error.cause.cause.message": "file does not exist",
				"error.cause.cause.cause":   nil,
			},
		},
		{
			name: "a connection and its lookup",
			err: altshiftErrors.New(fmt.Errorf("dial: %w", &net.OpError{
				Op: "dial", Net: "tcp",
				Source: &net.TCPAddr{IP: net.ParseIP("198.51.100.2"), Port: 50000},
				Addr:   server,
				Err:    &net.DNSError{Name: "example.com", Server: "203.0.113.53:53", Err: "no such host"},
			})),
			want: map[string]any{
				"error.context.client.ip":         "198.51.100.2",
				"error.context.server.ip":         "192.0.2.1",
				"error.context.server.port":       float64(443),
				"error.context.server.address":    "203.0.113.53:53",
				"error.context.network.transport": "tcp",
				"error.context.dns.question.name": "example.com",
				"error.cause.type":                "*net.OpError",
				"error.cause.cause.type":          "*net.DNSError",
				"error.cause.cause.cause":         nil,
			},
		},
		{
			name: "a request",
			err: &url.Error{Op: "Get", URL: "https://example.com/a", Err: &net.OpError{
				Op: "dial", Net: "tcp", Addr: server, Err: errRefused,
			}},
			want: map[string]any{
				"error.context.url.original":        "https://example.com/a",
				"error.context.http.request.method": "GET",
				"error.context.server.ip":           "192.0.2.1",
				"error.context.network.transport":   "tcp",
				"error.cause.type":                  "*net.OpError",
				"error.cause.cause.message":         "refused",
			},
		},
		{
			name: "a certificate",
			err: &url.Error{Op: "Get", URL: "https://example.org/", Err: &tls.CertificateVerificationError{
				UnverifiedCertificates: []*x509.Certificate{certificate},
				Err:                    &x509.HostnameError{Certificate: certificate, Host: "example.net"},
			}},
			want: map[string]any{
				"error.context.url.original":           "https://example.org/",
				"error.context.tls.server.subject":     "CN=example.org",
				"error.context.tls.server.issuer":      "CN=Example CA",
				"error.context.tls.client.server_name": "example.net",
				"error.cause.type":                     "*tls.CertificateVerificationError",
				"error.cause.cause.type":               "*x509.HostnameError",
			},
		},
		{
			name: "a request the error carries the context of",
			err: altshiftErrors.NewCtx(requestContext, &url.Error{
				Op: "Get", URL: "https://example.com/a", Err: errBoom,
			}),
			want: map[string]any{
				"error.context.url.full":            "https://example.com/full",
				"error.context.url.original":        "https://example.com/a",
				"error.context.http.request.id":     "r1",
				"error.context.http.request.method": "GET",
				"error.cause.message":               "boom",
				"error.cause.cause":                 nil,
			},
		},
		{
			name: "causes within causes",
			err: altshiftErrors.New(fmt.Errorf("outer: %w",
				altshiftErrors.New(fmt.Errorf("middle: %w", &customError{msg: "inner"})),
			)),
			want: map[string]any{
				"error.message":             "outer: middle: inner",
				"error.cause.message":       "middle: inner",
				"error.cause.cause.message": "inner",
				"error.cause.cause.type":    "*log.customError",
				"error.cause.cause.cause":   nil,
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var buffer bytes.Buffer
			logger := slog.New(&ContextHandler{
				Next:       slog.NewJSONHandler(&buffer, &slog.HandlerOptions{ReplaceAttr: dropTime}),
				Extractors: []ContextExtractor{&ErrorContextExtractor{ContextExtractors: []ContextExtractor{requestExtractor}}},
			})
			logger.ErrorContext(context2.WithError(context.Background(), testCase.err), "failed")

			var line map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(buffer.Bytes()), &line, jsontext.AllowDuplicateNames(false)); err != nil {
				t.Fatalf("%s: %v: %s", testCase.name, err, buffer.String())
			}

			for path, want := range testCase.want {
				got, found := lookUp(line, strings.Split(path, "."))
				if want == nil {
					if found {
						t.Errorf("%s: %s = %v, want none: %s", testCase.name, path, got, buffer.String())
					}
					continue
				}
				if got != want {
					t.Errorf("%s: %s = %v, want %v: %s", testCase.name, path, got, want, buffer.String())
				}
			}
		})
	}
}

// lookUp is the value at the path of nested objects, and whether there is one.
func lookUp(object map[string]any, path []string) (any, bool) {
	var current any = object
	for _, name := range path {
		members, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		if current, ok = members[name]; !ok {
			return nil, false
		}
	}
	return current, true
}
