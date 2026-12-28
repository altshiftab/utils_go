package response_writer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"

	altshiftContext "github.com/altshiftab/utils_go/pkg/context"
	altshiftGzip "github.com/altshiftab/utils_go/pkg/encoding/gzip"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	muxErrors "github.com/altshiftab/utils_go/pkg/http/mux/errors"
	muxTypesResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/content_type"
	altshiftHttpUtils "github.com/altshiftab/utils_go/pkg/http/utils"
)

const (
	cacheControlHeaderName = "Cache-Control"
	sameOrigin             = "same-origin"
)

var DefaultHeaders = map[string]string{
	cacheControlHeaderName:         "no-store",
	"X-Content-Type-Options":       "nosniff",
	"Cross-Origin-Resource-Policy": sameOrigin,
}

const (
	// object-src 'none' — OWASP ASVS 5.0.0, V3.4.3 (L2): "Verify that the application's Content Security Policy
	// includes object-src 'none' to prevent plugin-based code execution vulnerabilities."
	//
	// upgrade-insecure-requests — transparently rewrites insecure (http) subresource requests to https.
	//
	// TODO: Consider adding back webrtc 'block' in the future — RTCPeerConnection bypasses fetch directives
	// (connect-src/default-src) and can be abused for data exfiltration; blocking it closes a channel no other
	// directive covers.
	DefaultContentSecurityPolicyString = "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; upgrade-insecure-requests"
)

var DefaultDocumentHeaders = map[string]string{
	"Cross-Origin-Opener-Policy":   sameOrigin,
	"Cross-Origin-Embedder-Policy": "require-corp",
	// Asks for a process of the origin's own, apart from the other origins of its site. The two headers above
	// give a document that already, so this is for one that has to drop the embedder policy, to frame a page
	// that does not opt in. It is on every document since a browser goes by the first answer it has from an
	// origin. It is a hint, which a browser may leave unheeded, and not a boundary to rely on.
	"Origin-Agent-Cluster":    "?1",
	"Content-Security-Policy": DefaultContentSecurityPolicyString,
	"Permissions-Policy":      "geolocation=(), microphone=(), camera=(), payment=(), usb=(), display-capture=()",
	"Referrer-Policy":         sameOrigin,
}

type ResponseWriter struct {
	http.ResponseWriter
	IsHeadRequest      bool
	WriteHeaderCalled  bool
	WriteCalled        bool
	NoStoreWrittenBody bool
	// MaxStoredBodySize is how much of the body WrittenBody keeps, for the request's log line; zero keeps
	// all of it. Every byte goes to the client either way, and WrittenBodySize counts them all.
	MaxStoredBodySize int

	WrittenStatusCode int
	WrittenBody       []byte
	// WrittenBodySize is how many bytes of body were written, kept or not.
	WrittenBodySize int
	// StreamCut is whether a streamed body ended before its end, with its status and headers sent. Whoever
	// serves the request must then cut the connection, by panicking with http.ErrAbortHandler: returning
	// would have the client take the part for the whole.
	StreamCut bool

	DefaultHeaders         map[string]string
	DefaultDocumentHeaders map[string]string
}

// Unwrap returns the ResponseWriter this one wraps. http.ResponseController
// follows it to reach the connection.
//
// Without it every controller call -- Flush, SetReadDeadline, SetWriteDeadline
// -- fails with http.ErrNotSupported for every handler behind the mux, however
// capable the wrapped writer is. The embedded field above is an *interface*, so
// it promotes only Header, Write and WriteHeader; a type assertion for
// http.Flusher against this struct finds nothing. Nothing reports the failure
// unless the caller inspects the error, so a handler lifting a per-request
// deadline reads as correct and does nothing at all -- which is how a 60s
// ReadTimeout went on killing streaming uploads through reverse_proxy after it
// had supposedly been exempted.
//
// Hijack is unaffected: baseMux hijacks the original writer before wrapping it.
func (responseWriter *ResponseWriter) Unwrap() http.ResponseWriter {
	return responseWriter.ResponseWriter
}

func (responseWriter *ResponseWriter) WriteHeader(statusCode int) {
	responseWriter.WriteHeaderCalled = true
	responseWriter.WrittenStatusCode = statusCode
	responseWriter.ResponseWriter.WriteHeader(statusCode)
}

func (responseWriter *ResponseWriter) Write(data []byte) (int, error) {
	responseWriter.WriteCalled = true

	if !responseWriter.WriteHeaderCalled {
		statusCode := http.StatusOK
		if len(data) == 0 {
			statusCode = http.StatusNoContent
		}
		responseWriter.WriteHeader(statusCode)
	}

	if responseWriter.IsHeadRequest || len(data) == 0 {
		return 0, nil
	}

	responseWriter.WrittenBodySize += len(data)
	if !responseWriter.NoStoreWrittenBody {
		kept := data
		if limit := responseWriter.MaxStoredBodySize; limit > 0 {
			kept = data[:min(len(data), max(limit-len(responseWriter.WrittenBody), 0))]
		}
		responseWriter.WrittenBody = append(responseWriter.WrittenBody, kept...)
	}

	n, err := responseWriter.ResponseWriter.Write(data)
	if err != nil {
		return n, altshiftErrors.NewWithTrace(fmt.Errorf("http response writer write: %w", err))
	}

	return n, nil
}

// WriteResponse writes a response, whole or as a stream. Where it fails before anything has been sent, the
// headers are left as they were, for what is answered instead: it must not carry this response's, its length
// among them.
func (responseWriter *ResponseWriter) WriteResponse(
	ctx context.Context,
	response *muxTypesResponse.Response,
	acceptEncoding *altshiftHttpTypes.AcceptEncoding,
) error {
	if response == nil {
		return nil
	}

	headerBefore := responseWriter.Header().Clone()

	err := responseWriter.writeResponse(ctx, response, acceptEncoding)
	if err != nil && !responseWriter.WriteHeaderCalled {
		header := responseWriter.Header()
		clear(header)
		maps.Copy(header, headerBefore)
	}

	return err
}

func (responseWriter *ResponseWriter) writeResponse(
	ctx context.Context,
	response *muxTypesResponse.Response,
	acceptEncoding *altshiftHttpTypes.AcceptEncoding,
) error {
	var defaultHeaders map[string]string
	if responseWriterDefaultHeaders := responseWriter.DefaultHeaders; responseWriterDefaultHeaders == nil {
		defaultHeaders = DefaultHeaders
	} else {
		defaultHeaders = responseWriterDefaultHeaders
	}

	var defaultDocumentHeaders map[string]string
	if responseWriterDefaultDocumentHeaders := responseWriter.DefaultDocumentHeaders; responseWriterDefaultDocumentHeaders == nil {
		defaultDocumentHeaders = DefaultDocumentHeaders
	} else {
		defaultDocumentHeaders = responseWriterDefaultDocumentHeaders
	}

	skippedDefaultHeadersSet := make(map[string]struct{})

	body := response.Body
	bodyStreamer := response.BodyStreamer
	hasBody := len(body) != 0 || bodyStreamer != nil

	// A 200 for an empty file is still that file, and of the type it has: a browser refuses a module
	// script it is not told is JavaScript, and under nosniff any script or stylesheet. Only a
	// response without content at all leaves a Content-Type nothing to describe.
	hasContent := hasBody || statusHasContent(response.StatusCode)

	var contentTypeString *string
	var contentEncodingString *string

	cacheControlSet := make(map[string]struct{})
	var varyValues []string

	responseWriterHeader := responseWriter.Header()

	for _, header := range response.Headers {
		if header == nil || header.Name == "" {
			continue
		}

		canonicalHeaderName := http.CanonicalHeaderKey(header.Name)
		headerValue := header.Value

		if canonicalHeaderName == "Content-Type" {
			contentTypeString = &headerValue
			if !hasContent {
				continue
			}
		}

		// An encoding is a property of bytes, and an empty body has none that were encoded,
		// whatever its status.
		if canonicalHeaderName == "Content-Encoding" {
			contentEncodingString = &headerValue
			if !hasBody {
				continue
			}
		}

		if canonicalHeaderName == cacheControlHeaderName {
			for _, cacheControlValue := range strings.Split(headerValue, ",") {
				cacheControlSet[strings.ToLower(strings.TrimSpace(cacheControlValue))] = struct{}{}
			}
		}

		// NOTE: By using `Overwrite` with an empty value, one effectively clears a default header without providing
		// a new value.

		if _, ok := defaultHeaders[canonicalHeaderName]; ok {
			if !header.Overwrite {
				continue
			}
			skippedDefaultHeadersSet[canonicalHeaderName] = struct{}{}
		}

		if _, ok := defaultDocumentHeaders[canonicalHeaderName]; ok {
			if !header.Overwrite {
				continue
			}
			skippedDefaultHeadersSet[canonicalHeaderName] = struct{}{}
		}

		if canonicalHeaderName == "Vary" {
			for _, varyValue := range strings.Split(headerValue, ",") {
				varyValues = append(varyValues, strings.TrimSpace(varyValue))
			}
			continue
		}

		responseWriterHeader.Add(canonicalHeaderName, headerValue)
	}
	for headerName, headerValue := range defaultHeaders {
		canonicalHeaderName := http.CanonicalHeaderKey(headerName)

		if _, ok := skippedDefaultHeadersSet[canonicalHeaderName]; ok {
			continue
		}

		if canonicalHeaderName == cacheControlHeaderName {
			for _, cacheControlValue := range strings.Split(headerValue, ",") {
				cacheControlSet[strings.ToLower(strings.TrimSpace(cacheControlValue))] = struct{}{}
			}
		}

		if canonicalHeaderName == "Vary" {
			for _, varyValue := range strings.Split(headerValue, ",") {
				varyValues = append(varyValues, strings.TrimSpace(varyValue))
			}
			continue
		}

		if headerValue == "" {
			continue
		}

		responseWriterHeader.Add(canonicalHeaderName, headerValue)
	}

	if contentTypeString != nil {
		contentTypeData := []byte(*contentTypeString)
		contentType, err := content_type.Parse(contentTypeData)
		if err != nil {
			return altshiftErrors.New(fmt.Errorf("parse content type: %w", err), contentTypeData)
		}
		if contentType == nil {
			return altshiftErrors.NewWithTrace(nil_error.New("content type"), contentTypeData)
		}

		var useDocumentHeaders bool

		effectiveContentTypeValues := []string{
			strings.ToLower(contentType.Subtype),
			contentType.GetStructuredSyntaxName(true),
		}
		for _, effectiveContentTypeValue := range effectiveContentTypeValues {
			switch effectiveContentTypeValue {
			case "html", "xhtml", "xml", "svg":
				useDocumentHeaders = true
			}
		}

		if useDocumentHeaders {
			for headerName, headerValue := range defaultDocumentHeaders {
				canonicalHeaderName := http.CanonicalHeaderKey(headerName)

				if _, ok := skippedDefaultHeadersSet[canonicalHeaderName]; ok {
					continue
				}

				// What is said about a document replaces what is said about a response in general,
				// rather than being said alongside it. A content security policy is the case that
				// matters: a browser enforces every policy it is sent, so a document carrying both
				// would be held to what the two permit between them -- which, where the general one
				// permits nothing, is nothing.
				responseWriterHeader.Set(canonicalHeaderName, headerValue)
			}
		}
	}

	// The effective policy is settled at this point, whether it came from a
	// response header (e.g. one patched by the service) or the defaults.
	if inlineScriptHashes := response.InlineScriptHashes; len(inlineScriptHashes) != 0 {
		if policyString := responseWriterHeader.Get(contentSecurityPolicyHeaderName); policyString != "" {
			mergedPolicyString, err := applyInlineScriptHashes(policyString, inlineScriptHashes)
			if err != nil {
				return fmt.Errorf("apply inline script hashes: %w", err)
			}
			responseWriterHeader.Set(contentSecurityPolicyHeaderName, mergedPolicyString)
		}
	}

	_, noStore := cacheControlSet["no-store"]

	if !noStore && len(varyValues) > 0 {
		responseWriterHeader.Add("Vary", strings.Join(varyValues, ", "))
	}

	// Try to compress the body if it is of a decent size, and
	shouldTryToCompressBody := len(body) > 1000 &&
		// ... no content encoding is applied
		contentEncodingString == nil &&
		// ... the client indicates that it supports encoded content
		acceptEncoding != nil &&
		// ... the response body is not sensitive (compressing could theoretically enable attacks)
		!response.SensitiveBody &&
		// ... the response concerns a non-static resource (static resources should provide encoded values explicitly,
		// and I don't want to add a `Vary` header like this)
		noStore

	if shouldTryToCompressBody {
		// NOTE: The case where `identify` effectively has a quality value of 0 should be handled elsewhere.
		switch altshiftHttpUtils.GetMatchingContentEncoding(acceptEncoding.GetPriorityOrderedEncodings(), []string{"gzip"}) {
		case "gzip":
			gzipBody, err := altshiftGzip.MakeGzipData(ctx, body)
			if err != nil {
				slog.WarnContext(
					altshiftContext.WithError(
						ctx,
						altshiftErrors.New(fmt.Errorf("make gzip data: %w", err), body),
					),
					"An error occurred when making Gzip data.",
				)
			}

			if len(gzipBody) < len(body) {
				body = gzipBody
				responseWriterHeader.Set("Content-Encoding", "gzip")
			}
		}
	}

	if bodyStreamer != nil {
		if err := responseWriter.writeStream(response); err != nil {
			responseWriter.StreamCut = responseWriter.WriteHeaderCalled

			return fmt.Errorf("write stream: %w", err)
		}

		return nil
	}

	if response.StatusCode != 0 {
		responseWriter.WriteHeader(response.StatusCode)
	}

	if _, err := responseWriter.Write(body); err != nil {
		return fmt.Errorf("mux response writer write: %w", err)
	}

	return nil
}

// writeStream writes the status and the streamed body of a response whose headers are set.
//
// How the body is framed is left to net/http, which knows the protocol: by a Content-Length header where
// there is one, and otherwise chunked in HTTP/1.1 and by the stream's end in HTTP/2.
func (responseWriter *ResponseWriter) writeStream(response *muxTypesResponse.Response) error {
	if !canFlush(responseWriter.ResponseWriter) {
		return muxErrors.ErrNoResponseWriterFlusher
	}

	if _, ok := responseWriter.Header()["Transfer-Encoding"]; ok {
		return muxErrors.ErrTransferEncodingAlreadySet
	}

	controller := http.NewResponseController(responseWriter.ResponseWriter)

	// A writer without deadlines, as a test's recorder, is written to without one.
	setWriteDeadline := func(deadline time.Time) error {
		if response.StreamWriteTimeout <= 0 {
			return nil
		}

		if err := controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return altshiftErrors.NewWithTrace(fmt.Errorf("http response controller set write deadline: %w", err))
		}

		return nil
	}

	// The status waits for the first chunk, before which nothing would be sent anyway: a stream that fails
	// at once can then still be answered with an error.
	writeStatus := func() {
		if response.StatusCode != 0 && !responseWriter.WriteHeaderCalled {
			responseWriter.WriteHeader(response.StatusCode)
		}
	}

	for bodyChunk, err := range response.BodyStreamer {
		if err != nil {
			return fmt.Errorf("body streamer: %w", err)
		}

		// With no status given, a write of nothing would be answered as a response with no content.
		if len(bodyChunk) == 0 && response.StatusCode == 0 && !responseWriter.WriteHeaderCalled {
			continue
		}

		if err := setWriteDeadline(time.Now().Add(response.StreamWriteTimeout)); err != nil {
			return err
		}

		writeStatus()

		if _, err := responseWriter.Write(bodyChunk); err != nil {
			return fmt.Errorf("mux response writer write: %w", err)
		}

		// A HEAD request is answered by the headers, which are the same whatever the stream goes on to say.
		if responseWriter.IsHeadRequest {
			break
		}

		// Unlike http.Flusher's, the controller's flush says whether the chunk could be sent.
		if err := controller.Flush(); err != nil {
			return altshiftErrors.NewWithTrace(fmt.Errorf("http response controller flush: %w", err))
		}

		// How long the next chunk is in coming is not the client's doing.
		if err := setWriteDeadline(time.Time{}); err != nil {
			return err
		}
	}

	// What ends the response is written once this returns, to a client that may have stopped reading.
	// net/http lifts the deadline before the connection serves another request.
	if err := setWriteDeadline(time.Now().Add(response.StreamWriteTimeout)); err != nil {
		return err
	}

	writeStatus()

	if _, err := responseWriter.Write([]byte{}); err != nil {
		return fmt.Errorf("mux response writer write (empty chunk): %w", err)
	}

	return nil
}

// canFlush says whether a response controller can flush the writer: it, or one it wraps, is a flusher.
func canFlush(writer http.ResponseWriter) bool {
	for {
		switch converted := writer.(type) {
		case http.Flusher, interface{ FlushError() error }:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			writer = converted.Unwrap()
		default:
			return false
		}
	}
}

// statusHasContent says whether a response of the status carries content, if only an empty one.
// No status is taken as 204, which is what Write makes of it when the body is empty.
func statusHasContent(statusCode int) bool {
	switch {
	case statusCode == 0,
		statusCode >= 100 && statusCode < 200,
		statusCode == http.StatusNoContent,
		statusCode == http.StatusResetContent,
		statusCode == http.StatusNotModified:
		return false
	}
	return true
}
