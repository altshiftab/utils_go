package log

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"time"

	context2 "github.com/altshiftab/utils_go/pkg/context"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftJws "github.com/altshiftab/utils_go/pkg/json/jose/jws"
	"github.com/altshiftab/utils_go/pkg/log/handler/tree"
	altshiftStrings "github.com/altshiftab/utils_go/pkg/strings"
)

type ContextExtractor interface {
	Handle(context.Context, *slog.Record) error
}

// TextMasker is a context extractor that can also mask what a line of text says, which the error
// context extractor asks of each of its extractors that is one: an error's message and the values it
// carries are written out as text, as is the message of the record the error is logged with, and are
// masked as the extractor masks what it writes itself. The HTTP context extractor is one, masking the
// URLs a text is written with.
type TextMasker interface {
	MaskText(text string) string
}

// UrlMasker is a context extractor that can mask a URL known to be one, which finding it in a text
// cannot always do: a URL that failed to parse, which a *url.Error carries, may hold a space that
// ends what a text matcher takes for it. The HTTP context extractor is one.
type UrlMasker interface {
	MaskUrlString(raw string) string
}

// ContextUrlMasker is a UrlMasker that can also mask a URL relative to the request a context is for.
// A *url.Error may carry one: Go's client writes the Location of a redirect it refuses into it as
// sent, and a mask scoped to a domain cannot match a URL that names none. The context is the one
// the error carries, its own request's, never the logging context, whose request may be another.
type ContextUrlMasker interface {
	MaskUrlStringInContext(ctx context.Context, raw string) string
}

type ContextExtractorFunction func(context.Context, *slog.Record) error

func (cef ContextExtractorFunction) Handle(ctx context.Context, record *slog.Record) error {
	return cef(ctx, record)
}

// ExtractorErrorKey is where a record says that an extractor failed on it: among
// the log's own fields, as the size guard's truncation marker is, rather than
// under error, which is the error the record is about. A single key, not a group,
// so that it cannot meet another group of that name in one entry.
const ExtractorErrorKey = "log.extractor_error"

// PartialExtractionError is an extractor's failure to add some of what it would
// have, reported with what it did add vouched for: the handler keeps the
// extractor's fields and records the failure, where it otherwise takes them back.
type PartialExtractionError struct {
	Err error
}

func (e *PartialExtractionError) Error() string {
	if e == nil || e.Err == nil {
		return "partial extraction"
	}
	return e.Err.Error()
}

func (e *PartialExtractionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type ContextHandler struct {
	Next       slog.Handler
	Extractors []ContextExtractor
}

// WithAttrs returns a handler of its own, as slog requires: changing this one
// would hand the attributes to every logger that shares it, and to every record
// logged after, while those loggers read it from other goroutines.
func (contextHandler *ContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &ContextHandler{Next: contextHandler.Next.WithAttrs(attrs), Extractors: contextHandler.Extractors}
}

// WithGroup returns a handler of its own, for the reason WithAttrs does.
func (contextHandler *ContextHandler) WithGroup(name string) slog.Handler {
	return &ContextHandler{Next: contextHandler.Next.WithGroup(name), Extractors: contextHandler.Extractors}
}

func (contextHandler *ContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return contextHandler.Next.Enabled(ctx, level)
}

// Handle runs the extractors before passing the record on. One that fails costs
// the record what that extractor would have added, never the record itself: what
// it did add is taken back, unless it vouches for that by returning a
// PartialExtractionError itself, and the failure is recorded under
// ExtractorErrorKey. The message is not taken back: an extractor may have masked
// it, and taking that back would put back what was masked.
func (contextHandler *ContextHandler) Handle(ctx context.Context, record slog.Record) error {
	var extractorErrs []error

	for _, extractor := range contextHandler.Extractors {
		if extractor == nil {
			continue
		}

		snapshot := record.Clone()
		if err := extractor.Handle(ctx, &record); err != nil {
			// The extractor's own error, not one it wraps: an extractor that wraps
			// another's partial failure in a total one of its own vouches for nothing.
			if _, partial := err.(*PartialExtractionError); !partial { //nolint:errorlint // Deliberately not errors.As; see above.
				message := record.Message
				record = snapshot
				record.Message = message
			}
			extractorErrs = append(extractorErrs, fmt.Errorf("extractor handle: %w", err))
		}
	}

	if len(extractorErrs) > 0 {
		record.AddAttrs(slog.String(ExtractorErrorKey, errors.Join(extractorErrs...).Error()))
	}

	return contextHandler.Next.Handle(ctx, record)
}

type ErrorContextExtractor struct {
	SkipCause         bool
	SkipInput         bool
	SkipStackTrace    bool
	SkipOutput        bool
	ContextExtractors []ContextExtractor
}

func (extractor *ErrorContextExtractor) MakeErrorAttrs(err error) []any {
	return extractor.makeErrorAttrs(context.Background(), err, !extractor.SkipCause) //nolint:contextcheck // Deliberate: no context but the ones the error carries; see makeErrorAttrs.
}

// makeErrorAttrs is MakeErrorAttrs with ctx the context of the error wrapping err, which a URL err
// carries is relative to where err carries none of its own: a fetch's *url.Error is a cause of the
// error that carries the HTTP context of its request. withCause is whether the attrs end with the
// chain of err's causes; a cause in that chain is described without one of its own, the chain
// already going on below it.
func (extractor *ErrorContextExtractor) makeErrorAttrs(ctx context.Context, err error, withCause bool) []any { //nolint:contextcheck // Deliberate: the context a URL is relative to is the error's own, not the caller's.
	if err == nil {
		return nil
	}

	if own := errorContext(err); own != nil {
		ctx = own
	}

	errorMessage := err.Error()
	errType := reflect.TypeOf(err).String()

	var attrs []any

	switch err.(type) { //nolint:errorlint // Deliberate: attrs describe this exact error; wrapped causes are handled level-by-level via CollectWrappedErrors.
	case *altshiftErrors.Error:
		break
	case *altshiftErrors.ExtendedError:
		break
	default:
		switch errType {
		case "*errors.errorString", "*fmt.wrapError":
			break
		default:
			attrs = append(attrs, slog.String("type", errType))
		}
	}

	if inputError, ok := err.(altshiftErrors.InputErrorI); ok && !extractor.SkipInput { //nolint:errorlint // Deliberate: attrs describe this exact error, not its wrapped causes.
		if input := inputError.GetInput(); input != nil {
			var inputSlice []any
			var typeName string
			switch typedInput := input.(type) {
			case []any:
				inputSlice = typedInput
			default:
				inputSlice = []any{typedInput}
				if t := reflect.TypeOf(input); t != nil {
					typeName = t.String()
				}
			}

			var textualRepresentations []string

			for _, inputElement := range inputSlice {
				textualRepresentation, err := altshiftStrings.MakeTextualRepresentation(inputElement)
				if err != nil {
					slog.Error(
						fmt.Sprintf(
							"An error occurred when making a textual representation of error input: %v",
							fmt.Errorf("make textual representation: %w", err),
						),
					)
					continue
				}

				// The net under the code that attaches values: a token written out here as text loses its
				// signature, as a header carrying one does, so that it cannot be presented again -- including
				// one attached by code written after the rule. It sees text only: a token attached as some
				// other value is that value's own to write out safely, as jws_object.Object does.
				textualRepresentations = append(textualRepresentations, extractor.maskText(altshiftJws.MaskSignatures(textualRepresentation)))
			}

			if len(textualRepresentations) != 0 {
				var logValue any = textualRepresentations
				if len(textualRepresentations) == 1 {
					logValue = textualRepresentations[0]
				}

				logArgs := []any{slog.Any("value", logValue)}
				if typeName != "" {
					logArgs = append(logArgs, slog.String("type", typeName))
				}

				attrs = append(attrs, slog.Group("input", logArgs...))
			}
		}
	}

	if withCause {
		wrappedErrors := altshiftErrors.CollectWrappedErrors(err)
		var lastWrappedErrorAttrs []any

		for i := len(wrappedErrors) - 1; i >= 0; i-- {
			wrappedError := wrappedErrors[i]
			if wrappedError == nil {
				continue
			}

			switch reflect.TypeOf(wrappedError).String() {
			case "*errors.joinError", "*fmt.wrapError":
				continue
			}

			wrappedErrorAttrs := extractor.makeErrorAttrs(ctx, wrappedError, false)

			if lastWrappedErrorAttrs != nil {
				wrappedErrorAttrs = append(
					wrappedErrorAttrs,
					slog.Group("cause", lastWrappedErrorAttrs...),
				)
			}

			lastWrappedErrorAttrs = wrappedErrorAttrs
		}

		if lastWrappedErrorAttrs != nil {
			if errType == "*errors.joinError" {
				return lastWrappedErrorAttrs
			}
			attrs = append(attrs, slog.Group("cause", lastWrappedErrorAttrs...))
		}
	}

	if codeError, ok := err.(altshiftErrors.CodeErrorI); ok { //nolint:errorlint // Deliberate: attrs describe this exact error, not its wrapped causes.
		if code := codeError.GetCode(); code != "" {
			attrs = append(attrs, slog.String("code", code))
		}
	}

	if idError, ok := err.(altshiftErrors.IdErrorI); ok { //nolint:errorlint // Deliberate: attrs describe this exact error, not its wrapped causes.
		if id := idError.GetId(); id != "" {
			attrs = append(attrs, slog.String("id", id))
		}
	}

	if stackTraceError, ok := err.(altshiftErrors.StackTraceErrorI); ok && !extractor.SkipStackTrace { //nolint:errorlint // Deliberate: attrs describe this exact error, not its wrapped causes.
		if stackTrace := stackTraceError.GetStackTrace(); stackTrace != "" {
			attrs = append(attrs, slog.String("stack_trace", stackTrace))
		}
	}

	if execExitError, ok := err.(*exec.ExitError); ok { //nolint:errorlint // Deliberate: attrs describe this exact error, not its wrapped causes.
		exitCode := execExitError.ExitCode()
		if exitCode != 0 {
			attrs = append(attrs, slog.String("code", strconv.Itoa(exitCode)))
		}

		if stderr := execExitError.Stderr; len(stderr) != 0 && !extractor.SkipOutput {
			attrs = append(
				attrs,
				slog.Group(
					"output",
					slog.String("stderr", string(stderr)),
					slog.String("type", "stderr"),
				),
			)
		}
	}

	if errorMessage != "" {
		// Masked as the inputs are: a message that formats a token in with %s would write it whole.
		attrs = append(attrs, slog.String("message", extractor.maskErrorText(ctx, err, errorMessage)))
	}

	return attrs
}

// maskErrorText is text an error is written into -- its own message, or the message of the record
// it is logged with -- masked as the error's message is: the URL a *url.Error carries as the URL it
// is, rather than as whatever a text matcher finds of it, then every token's signature and the URLs
// the text is written with. ctx is the context the URL is relative to; see maskUrl.
func (extractor *ErrorContextExtractor) maskErrorText(ctx context.Context, err error, text string) string {
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr.URL != "" {
		if masked := extractor.maskUrl(ctx, urlErr.URL); masked != urlErr.URL {
			text = strings.ReplaceAll(text, urlErr.URL, masked)
		}
	}

	return extractor.maskText(altshiftJws.MaskSignatures(text))
}

// errorContext is the context an error carries, or nil where it carries none.
func errorContext(err error) context.Context {
	if contextErr, ok := errors.AsType[altshiftErrors.ContextErrorI](err); ok {
		if contextPtr := contextErr.GetContext(); contextPtr != nil {
			return *contextPtr
		}
	}

	return nil
}

// maskUrl is a URL as each of the context extractors that masks URLs has it, relative to the request
// of ctx where an extractor can take it so and ctx is not nil; see UrlMasker and ContextUrlMasker.
func (extractor *ErrorContextExtractor) maskUrl(ctx context.Context, raw string) string {
	for _, contextExtractor := range extractor.ContextExtractors {
		if masker, ok := contextExtractor.(ContextUrlMasker); ok && masker != nil && ctx != nil {
			raw = masker.MaskUrlStringInContext(ctx, raw)
		} else if masker, ok := contextExtractor.(UrlMasker); ok && masker != nil {
			raw = masker.MaskUrlString(raw)
		}
	}

	return raw
}

// maskText is text as each of the context extractors that masks text has it; see TextMasker.
func (extractor *ErrorContextExtractor) maskText(text string) string {
	for _, contextExtractor := range extractor.ContextExtractors {
		if masker, ok := contextExtractor.(TextMasker); ok && masker != nil {
			text = masker.MaskText(text)
		}
	}

	return text
}

func (extractor *ErrorContextExtractor) Handle(ctx context.Context, record *slog.Record) error {
	if record == nil {
		return nil
	}

	// A context extractor that fails costs the error its context, not its
	// description: the failure is reported as partial, so that what was added
	// here is kept.
	var contextExtractorErrs []error

	if logErr, ok := ctx.Value(context2.ErrorContextKey).(error); ok {
		// The message is the caller's, and often has the error written into it, the URL it failed
		// for included. Masked as the error's own message is, it does not give away what that one
		// keeps back -- whatever the logging context carries: an error that holds the HTTP context
		// of its request, as a fetch's does, holds it for itself, and the HTTP context extractor
		// masks the message only for a logging context that carries one.
		record.Message = extractor.maskErrorText(errorContext(logErr), logErr, record.Message) //nolint:contextcheck // Deliberate: a URL the error carries is relative to its own request, not the logging context's.

		// The error's attrs and each kind of context it has are merged into one error group, added
		// once: two members of one name, which slog would write as given, are refused by the log
		// store, or one of them is lost.
		errorGroup := new(tree.Group)
		errorGroup.Merge(nil, slog.Group("error", extractor.MakeErrorAttrs(logErr)...)) //nolint:contextcheck // Deliberate: as for the message, the error's own context, not the logging one.
		addContext := func(attrs ...any) {
			errorGroup.Merge(nil, slog.Group("error", slog.Group("context", attrs...)))
		}

		if contextErr, ok := errors.AsType[altshiftErrors.ContextErrorI](logErr); ok {
			if contextErrCtxPtr := contextErr.GetContext(); contextErrCtxPtr != nil {
				contextErrCtx := *contextErrCtxPtr

				for _, contextExtractor := range extractor.ContextExtractors {
					if contextExtractor == nil {
						continue
					}

					// One of its own, so that a failing extractor leaves nothing behind.
					var metadataRecord slog.Record
					if err := contextExtractor.Handle(contextErrCtx, &metadataRecord); err != nil { //nolint:contextcheck // Deliberate: the context attached to the error is the one to extract metadata from.
						contextExtractorErrs = append(contextExtractorErrs, fmt.Errorf("context extractor handle: %w", err))
						continue
					}

					var attrs []any
					metadataRecord.Attrs(
						func(attr slog.Attr) bool {
							attrs = append(attrs, attr)
							return true
						},
					)

					if len(attrs) > 0 {
						addContext(attrs...)
						break
					}
				}
			}
		}

		if opErr, ok := errors.AsType[*net.OpError](logErr); ok {
			var contextAttrs []any

			if source := opErr.Source; source != nil {
				if clientAttrs := makeNetAddrAttrs(source); len(clientAttrs) > 0 {
					contextAttrs = append(contextAttrs, slog.Group("client", clientAttrs...))
				}
			}

			if addr := opErr.Addr; addr != nil {
				if serverAttrs := makeNetAddrAttrs(addr); len(serverAttrs) > 0 {
					contextAttrs = append(contextAttrs, slog.Group("server", serverAttrs...))
				}
			}

			if networkAttrs := makeNetworkAttrs(opErr); len(networkAttrs) > 0 {
				contextAttrs = append(contextAttrs, slog.Group("network", networkAttrs...))
			}

			if len(contextAttrs) > 0 {
				addContext(contextAttrs...)
			}
		}

		if dnsErr, ok := errors.AsType[*net.DNSError](logErr); ok {
			var contextAttrs []any

			if name := dnsErr.Name; name != "" {
				contextAttrs = append(contextAttrs, slog.Group("dns", slog.Group("question", slog.String("name", name))))
			}

			if server := dnsErr.Server; server != "" {
				contextAttrs = append(contextAttrs, slog.Group("server", slog.String("address", server)))
			}

			if len(contextAttrs) > 0 {
				addContext(contextAttrs...)
			}
		}

		if urlErr, ok := errors.AsType[*url.Error](logErr); ok {
			var contextAttrs []any

			// The URL a request was for, which the masks declared for a URL apply to wherever it is
			// written; masked as a URL, being known to be one. A token in it loses its signature, as
			// it does in the error's message, which has the same URL written into it.
			if urlStr := urlErr.URL; urlStr != "" {
				contextAttrs = append(contextAttrs, slog.Group("url", slog.String("original", altshiftJws.MaskSignatures(extractor.maskUrl(errorContext(logErr), urlStr))))) //nolint:contextcheck // Deliberate: the URL is relative to the error's own request.
			}

			if op := urlErr.Op; op != "" {
				contextAttrs = append(contextAttrs, slog.Group("http", slog.Group("request", slog.String("method", strings.ToUpper(op)))))
			}

			if len(contextAttrs) > 0 {
				addContext(contextAttrs...)
			}
		}

		if pathErr, ok := errors.AsType[*fs.PathError](logErr); ok {
			if path := pathErr.Path; path != "" {
				addContext(slog.Group("file", slog.String("path", path)))
			}
		}

		if certVerErr, ok := errors.AsType[*tls.CertificateVerificationError](logErr); ok {
			if certs := certVerErr.UnverifiedCertificates; len(certs) > 0 {
				if serverAttrs := makeTlsCertAttrs(certs[0]); len(serverAttrs) > 0 {
					addContext(slog.Group("tls", slog.Group("server", serverAttrs...)))
				}
			}
		}

		if hostErr, ok := errors.AsType[*x509.HostnameError](logErr); ok {
			var tlsAttrs []any

			if host := hostErr.Host; host != "" {
				tlsAttrs = append(tlsAttrs, slog.Group("client", slog.String("server_name", host)))
			}

			if serverAttrs := makeTlsCertAttrs(hostErr.Certificate); len(serverAttrs) > 0 {
				tlsAttrs = append(tlsAttrs, slog.Group("server", serverAttrs...))
			}

			if len(tlsAttrs) > 0 {
				addContext(slog.Group("tls", tlsAttrs...))
			}
		}

		record.AddAttrs(errorGroup.Render()...)
	}

	if len(contextExtractorErrs) > 0 {
		return &PartialExtractionError{Err: errors.Join(contextExtractorErrs...)}
	}

	return nil
}

func makeNetAddrAttrs(addr net.Addr) []any {
	switch typedAddr := addr.(type) {
	case *net.TCPAddr:
		return []any{
			slog.String("ip", typedAddr.IP.String()),
			slog.Int("port", typedAddr.Port),
		}
	case *net.UDPAddr:
		return []any{
			slog.String("ip", typedAddr.IP.String()),
			slog.Int("port", typedAddr.Port),
		}
	default:
		return []any{slog.String("address", addr.String())}
	}
}

func makeTlsCertAttrs(cert *x509.Certificate) []any {
	if cert == nil {
		return nil
	}

	var attrs []any

	if subject := cert.Subject.String(); subject != "" {
		attrs = append(attrs, slog.String("subject", subject))
	}

	if issuer := cert.Issuer.String(); issuer != "" {
		attrs = append(attrs, slog.String("issuer", issuer))
	}

	if notAfter := cert.NotAfter; !notAfter.IsZero() {
		attrs = append(attrs, slog.String("not_after", notAfter.UTC().Format(time.RFC3339Nano)))
	}

	if notBefore := cert.NotBefore; !notBefore.IsZero() {
		attrs = append(attrs, slog.String("not_before", notBefore.UTC().Format(time.RFC3339Nano)))
	}

	return attrs
}

func makeNetworkAttrs(opErr *net.OpError) []any {
	netStr := opErr.Net

	var transport string
	var ianaNumber string

	if strings.HasPrefix(netStr, "tcp") {
		transport = "tcp"
		ianaNumber = "6"
	} else if strings.HasPrefix(netStr, "udp") {
		transport = "udp"
		ianaNumber = "17"
	}

	var networkType string
	if strings.HasSuffix(netStr, "4") {
		networkType = "ipv4"
	} else if strings.HasSuffix(netStr, "6") {
		networkType = "ipv6"
	} else {
		for _, addr := range []net.Addr{opErr.Source, opErr.Addr} {
			if addr == nil {
				continue
			}
			var ip net.IP
			switch typedAddr := addr.(type) {
			case *net.TCPAddr:
				ip = typedAddr.IP
			case *net.UDPAddr:
				ip = typedAddr.IP
			}
			if ip != nil {
				if ip.To4() != nil {
					networkType = "ipv4"
				} else {
					networkType = "ipv6"
				}
				break
			}
		}
	}

	var attrs []any
	if transport != "" {
		attrs = append(attrs, slog.String("transport", transport))
	}
	if ianaNumber != "" {
		attrs = append(attrs, slog.String("iana_number", ianaNumber))
	}
	if networkType != "" {
		attrs = append(attrs, slog.String("type", networkType))
	}

	return attrs
}

func AttrsFromMap(m map[string]any) []any {
	var attrs []any
	for key, value := range m {
		if stringAnyMap, ok := value.(map[string]any); ok {
			attrs = append(attrs, slog.Group(key, AttrsFromMap(stringAnyMap)...))
		} else {
			attrs = append(attrs, slog.Any(key, value))
		}
	}
	return attrs
}
