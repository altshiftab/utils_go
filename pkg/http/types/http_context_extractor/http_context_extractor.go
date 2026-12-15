package http_context_extractor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	altshiftHttpContext "github.com/altshiftab/utils_go/pkg/http/context"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/forwarded_headers"
	altshiftHttpTypes "github.com/altshiftab/utils_go/pkg/http/types"
	"github.com/altshiftab/utils_go/pkg/http/types/authorization"
	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	csp "github.com/altshiftab/utils_go/pkg/http/types/content_security_policy"
	"github.com/altshiftab/utils_go/pkg/http/types/http_context_extractor/http_context_extractor_config"
	"github.com/altshiftab/utils_go/pkg/http/types/integrity_policy"
	"github.com/altshiftab/utils_go/pkg/http/types/reporting_api"
	"github.com/altshiftab/utils_go/pkg/iso3166"
	altshiftJson "github.com/altshiftab/utils_go/pkg/json"
	"github.com/altshiftab/utils_go/pkg/json/jose/jws"
	"github.com/altshiftab/utils_go/pkg/json/jose/jwt/types/claims/session_claims"
	altshiftLog "github.com/altshiftab/utils_go/pkg/log"
	"github.com/altshiftab/utils_go/pkg/net/types/domain_parts"
	"github.com/altshiftab/utils_go/pkg/schema"
	schemaUtils "github.com/altshiftab/utils_go/pkg/schema/utils"
	"github.com/altshiftab/utils_go/pkg/utils"
)

const maskedValue = "(MASKED)"

// maskJws masks a JWS compact serialization for the log: the signature, without which it cannot be
// presented again, and the subject in its payload. The rest of the header and the payload are kept;
// they say what the token was and for what, which is what the log is read for.
func maskJws(serialization string) string {
	if parts, err := jws.Split(serialization); err == nil {
		parts[1] = maskSubject(parts[1])
		parts[2] = maskedValue
		return strings.Join(parts[:], jws.Delimiter)
	}
	return maskedValue
}

// maskSubject masks the "sub" claim of a JWS payload, which in a session token names the person --
// an account id and an email address -- and keeps every other claim as it was, in its order. A
// payload that is not a base64url-encoded JSON object, or carries no subject, is returned as it
// came: there is no claim in it to mask.
func maskSubject(payload string) string {
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return payload
	}

	decoder := jsontext.NewDecoder(bytes.NewReader(decoded))
	if decoder.PeekKind() != '{' {
		return payload
	}

	var rewritten bytes.Buffer
	encoder := jsontext.NewEncoder(&rewritten)

	start, err := decoder.ReadToken()
	if err != nil || encoder.WriteToken(start) != nil {
		return payload
	}

	masked := false
	for decoder.PeekKind() != '}' {
		// Written, and read, before the value is: the decoder's next call voids the token.
		name, err := decoder.ReadToken()
		if err != nil || encoder.WriteToken(name) != nil {
			return payload
		}
		isSubject := name.String() == "sub"

		value, err := decoder.ReadValue()
		if err != nil {
			return payload
		}

		if isSubject {
			err = encoder.WriteToken(jsontext.String(maskedValue))
			masked = true
		} else {
			err = encoder.WriteValue(value)
		}
		if err != nil {
			return payload
		}
	}

	end, err := decoder.ReadToken()
	if err != nil || encoder.WriteToken(end) != nil || !masked {
		return payload
	}

	// The encoder ends a top-level value with a newline, which is no part of it.
	return base64.RawURLEncoding.EncodeToString(bytes.TrimSuffix(rewritten.Bytes(), []byte("\n")))
}

func maskSetCookieHeader(setCookieHeader string) string {
	header := http.Header{}
	header.Add("Set-Cookie", setCookieHeader)
	resp := &http.Response{Header: header}

	cookies := resp.Cookies()
	if len(cookies) == 0 {
		// Not one Go reads, which is no reason to log its value.
		return maskUnparsedCookie(setCookieHeader, true)
	}

	// Only the value is replaced; the cookie is reconstructed with the attributes it arrived with.
	// Those are the ones the response actually set, and a log that says otherwise says the wrong
	// thing -- so nothing is added here, whatever a cookie ought to carry.
	cookie := cookies[0] //nolint:gosec // Masking a cookie that was set, not setting one.
	cookie.Value = maskJws(cookie.Value)

	return cookie.String()
}

// maskCookieHeader masks each cookie's value. A pair Go would not read is kept
// by its name, its value masked all the same, rather than left out: a header
// logged without it would say that it was not sent.
func maskCookieHeader(cookieHeader string) string {
	var masked []string
	for pair := range strings.SplitSeq(cookieHeader, ";") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}

		if cookies, err := http.ParseCookie(pair); err == nil && len(cookies) == 1 && cookies[0] != nil {
			masked = append(masked, cookies[0].Name+"="+maskJws(cookies[0].Value))
			continue
		}

		masked = append(masked, maskUnparsedCookie(pair, false))
	}

	return strings.Join(masked, "; ")
}

// setCookieAttributes are the attributes a Set-Cookie header may carry, by
// lowercase name.
var setCookieAttributes = map[string]struct{}{
	"domain":      {},
	"expires":     {},
	"httponly":    {},
	"max-age":     {},
	"partitioned": {},
	"path":        {},
	"samesite":    {},
	"secure":      {},
}

// maskUnparsedCookie masks a cookie Go's parser would not read by its syntax
// alone, failing closed: the name is kept and the value masked, and with no name
// to be found the whole of it is masked. Of what follows the first semicolon,
// only the attributes a cookie may carry are kept, since in a cookie that does
// not parse, part of its value may well lie past one.
func maskUnparsedCookie(cookie string, keepAttributes bool) string {
	nameValue, attributes, _ := strings.Cut(cookie, ";")

	masked := maskedValue
	if name, _, hasValue := strings.Cut(nameValue, "="); hasValue {
		if name = strings.TrimSpace(name); name != "" {
			masked = name + "=" + maskedValue
		}
	}

	if !keepAttributes {
		return masked
	}

	var builder strings.Builder
	builder.WriteString(masked)
	for attribute := range strings.SplitSeq(attributes, ";") {
		attribute = strings.TrimSpace(attribute)
		attributeName, _, _ := strings.Cut(attribute, "=")
		if _, ok := setCookieAttributes[strings.ToLower(strings.TrimSpace(attributeName))]; ok {
			builder.WriteString("; ")
			builder.WriteString(attribute)
		}
	}

	return builder.String()
}

func maskBasicAuth(value string) string {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return maskedValue
	}

	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return maskedValue
	}

	return base64.StdEncoding.EncodeToString([]byte(parts[0]+":")) + maskedValue
}

func extractNormalizedHeaders(host string, header http.Header, maskedHeaders map[string]struct{}) string {
	var headerStrings []string

	if host != "" {
		headerStrings = append(headerStrings, fmt.Sprintf("Host: %s\r\n", host))
	}

	for name, values := range header {
		for _, value := range values {
			if _, ok := maskedHeaders[name]; ok {
				value = maskedValue
			} else if name == "Set-Cookie" {
				value = maskSetCookieHeader(value)
			} else if name == "Authorization" {
				parsedValue, err := authorization.Parse([]byte(value))
				if err == nil && parsedValue != nil {
					for k := range parsedValue.Params {
						parsedValue.Params[k] = maskedValue
					}

					if strings.EqualFold(parsedValue.Scheme, "basic") {
						parsedValue.Token68 = maskBasicAuth(parsedValue.Token68)
					} else {
						parsedValue.Token68 = maskJws(parsedValue.Token68)
					}

					value = parsedValue.String()
				} else {
					value = maskedValue
				}
			} else if name == "Cookie" {
				value = maskCookieHeader(value)
			} else if name == "X-Goog-Iap-Jwt-Assertion" {
				value = maskJws(value)
			} else if name == "Dpop" {
				// A DPoP proof (RFC 9449), under the name Go canonicalizes "DPoP" to. Its
				// claims say which request it was made for and are kept; the signature is
				// what replaying it within its window takes, so it goes.
				value = maskJws(value)
			} else if name == "X-Goog-Api-Key" {
				// A Google API key, as the Gemini client and others send it. It is
				// opaque rather than a JWS, so nothing of it is kept.
				value = maskedValue
			}

			headerStrings = append(headerStrings, fmt.Sprintf("%s: %s\r\n", name, value))
		}
	}

	return strings.Join(headerStrings, "")
}

func extractJwtStrings(header http.Header) []string {
	var candidates []string

	if authHeader := header.Get("Authorization"); authHeader != "" {
		if scheme, token, found := strings.Cut(authHeader, " "); found && strings.EqualFold(scheme, "bearer") && token != "" {
			candidates = append(candidates, token)
		}
	}

	for _, cookie := range (&http.Request{Header: header}).Cookies() {
		if cookie.Value != "" {
			candidates = append(candidates, cookie.Value)
		}
	}

	return candidates
}

func decodeJwtPayload(token string) (map[string]any, error) {
	parts, err := jws.Split(token)
	if err != nil {
		return nil, err
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}

	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}

	return claims, nil
}

func userFromSessionClaims(claims *session_claims.Claims) *schema.User {
	sub := claims.Subject
	if sub == "" {
		return nil
	}

	// A session subject is "<account id>:<email address>". The account id names the person to
	// whoever can look it up, which is all the log needs; the address is left out of it.
	subjectId, _, found := strings.Cut(sub, ":")
	if !found {
		return nil
	}

	user := &schema.User{
		Id:         subjectId,
		Unverified: true,
	}

	if azp := claims.AuthorizedParty; azp != "" {
		if tenantId, tenantName, found := strings.Cut(azp, ":"); found {
			if tenantId != "" || tenantName != "" {
				user.Group = &schema.Group{
					Id:   tenantId,
					Name: tenantName,
				}
			}
		}
	}

	user.Roles = claims.Roles

	return user
}

func userFromSubClaim(sub string) *schema.User {
	user := &schema.User{Unverified: true}

	if strings.Contains(sub, "@") {
		user.Email = sub
	} else {
		user.Name = sub
	}

	return user
}

func userFromBasicAuth(header http.Header) *schema.User {
	authHeader := header.Get("Authorization")
	if authHeader == "" {
		return nil
	}

	scheme, credentials, found := strings.Cut(authHeader, " ")
	if !found || !strings.EqualFold(scheme, "basic") || credentials == "" {
		return nil
	}

	decoded, err := base64.StdEncoding.DecodeString(credentials)
	if err != nil {
		return nil
	}

	username, _, found := strings.Cut(string(decoded), ":")
	if !found || username == "" {
		return nil
	}

	user := &schema.User{Unverified: true}
	if strings.Contains(username, "@") {
		user.Email = username
	} else {
		user.Name = username
	}

	return user
}

func extractUnverifiedUser(header http.Header) *schema.User {
	for _, token := range extractJwtStrings(header) {
		claims, err := decodeJwtPayload(token)
		if err != nil {
			continue
		}

		if sessionClaims, err := session_claims.New(claims); err == nil && sessionClaims != nil {
			if user := userFromSessionClaims(sessionClaims); user != nil {
				return user
			}
		}

		if sub, ok := claims["sub"].(string); ok && sub != "" {
			return userFromSubClaim(sub)
		}
	}

	if user := userFromBasicAuth(header); user != nil {
		return user
	}

	return nil
}

// pathMatches reports whether the incoming request path matches the pattern.
// A pattern with a trailing "/*" matches any incoming path under that segment
// prefix (e.g. "/api/customers/*" matches "/api/customers/123" but not
// "/api/customers"). An empty pattern matches anything. Otherwise the
// comparison is an exact equality check.
func pathMatches(pattern, incoming string) bool {
	if pattern == "" {
		return true
	}
	if strings.HasSuffix(pattern, "/*") {
		// Keep the trailing "/" in the prefix so we don't accidentally match
		// sibling paths like "/api/customers-v2/...".
		return strings.HasPrefix(incoming, pattern[:len(pattern)-1])
	}
	return pattern == incoming
}

// urlMatchesPattern says whether a pattern applies to a URL and, where it does, which of the
// parameters it declares that URL carries.
//
// The third result asks for the whole query to be replaced instead. It is returned for a query that
// cannot be read: a declared parameter may well be in there, and a query nothing can parse is one
// nothing can vouch for, so the safe reading of it is that it holds a secret.
func urlMatchesPattern(pattern *schema.Url, incoming *schema.Url) (bool, []string, bool) {
	if pattern == nil || incoming == nil {
		return false, nil, false
	}

	if pattern.Domain != "" && pattern.Domain != incoming.Domain {
		return false, nil, false
	}
	if !pathMatches(pattern.Path, incoming.Path) {
		return false, nil, false
	}
	if pattern.RegisteredDomain != "" && pattern.RegisteredDomain != incoming.RegisteredDomain {
		return false, nil, false
	}
	if pattern.Subdomain != "" && pattern.Subdomain != incoming.Subdomain {
		return false, nil, false
	}
	if pattern.TopLevelDomain != "" && pattern.TopLevelDomain != incoming.TopLevelDomain {
		return false, nil, false
	}

	if pattern.Query == "" {
		return true, nil, false
	}

	// The pattern is the service's own declaration rather than anything a client sent. One that
	// cannot be read names no parameters, and so masks nothing.
	patternQuery, err := url.ParseQuery(pattern.Query)
	if err != nil {
		return false, nil, false
	}

	// ParseQuery hands back the pairs it did read alongside the error, and a browser will send a
	// query it rejects -- a stray percent sign in an unrelated parameter is enough, and the page
	// still opens, because URL.Query() drops the pair it cannot read and keeps the rest. The pairs
	// that did read are masked by name; the ones that did not are covered by replacing the whole
	// query, since bailing here would leave the credential in the log in full.
	incomingQuery, incomingErr := url.ParseQuery(incoming.Query)

	var paramsToMask []string
	for paramName := range patternQuery {
		if incomingQuery.Has(paramName) {
			paramsToMask = append(paramsToMask, paramName)
		}
	}

	return true, paramsToMask, incomingErr != nil
}

// masksUrls reports whether anything is declared to be masked in a URL: a query parameter, or a part
// of a path.
func (e *Extractor) masksUrls() bool {
	return len(e.MaskedUrlParams) > 0 || len(e.MaskedUrlPaths) > 0
}

// masksOnlyQueries reports whether what is masked in a URL is all in its query, so that a URL with
// none is left as it is without being read.
func (e *Extractor) masksOnlyQueries() bool {
	return len(e.MaskedUrlPaths) == 0
}

func (e *Extractor) maskUrl(urlStruct *schema.Url) {
	if urlStruct == nil || !e.masksUrls() {
		return
	}

	// After the query: its patterns are matched on the path, which is the request's own until then.
	defer e.maskUrlPath(urlStruct)

	if len(e.MaskedUrlParams) == 0 {
		return
	}

	paramsToMask := make(map[string]struct{})
	maskWholeQuery := false
	for _, maskedUrlParam := range e.MaskedUrlParams {
		if matches, params, whole := urlMatchesPattern(maskedUrlParam, urlStruct); matches {
			if whole {
				maskWholeQuery = true
			}
			for _, param := range params {
				paramsToMask[param] = struct{}{}
			}
		}
	}

	// A query that could not be read, on a path something was declared secret for. Which parameter
	// holds what is unknowable, so the whole of it goes.
	if maskWholeQuery {
		replaceQuery := func(urlStr string) string {
			if urlStr == "" {
				return urlStr
			}

			// Parse does not read the query -- only Query() and ParseQuery do -- so a query
			// neither of those accepts still parses here, and is replaced wholesale.
			parsedUrl, err := url.Parse(urlStr)
			if err != nil || parsedUrl.RawQuery == "" {
				return urlStr
			}

			parsedUrl.RawQuery = maskedValue

			return parsedUrl.String()
		}

		urlStruct.Full = replaceQuery(urlStruct.Full)
		urlStruct.Original = replaceQuery(urlStruct.Original)
		if urlStruct.Query != "" {
			urlStruct.Query = maskedValue
		}

		return
	}

	if len(paramsToMask) == 0 {
		return
	}

	maskQueryParams := func(urlStr string) string {
		if urlStr == "" {
			return urlStr
		}

		parsedUrl, err := url.Parse(urlStr)
		if err != nil {
			return urlStr
		}

		queryValues := parsedUrl.Query()
		modified := false
		for param := range paramsToMask {
			if queryValues.Has(param) {
				queryValues.Set(param, maskedValue)
				modified = true
			}
		}

		if modified {
			parsedUrl.RawQuery = queryValues.Encode()
			return parsedUrl.String()
		}

		return urlStr
	}

	urlStruct.Full = maskQueryParams(urlStruct.Full)
	urlStruct.Original = maskQueryParams(urlStruct.Original)

	if urlStruct.Query != "" {
		parsedQuery, err := url.ParseQuery(urlStruct.Query)
		if err == nil {
			modified := false
			for param := range paramsToMask {
				if parsedQuery.Has(param) {
					parsedQuery.Set(param, maskedValue)
					modified = true
				}
			}
			if modified {
				urlStruct.Query = parsedQuery.Encode()
			}
		}
	}
}

// maskUrlPath replaces, in the path of a URL the path masks match, what they declare not for the log;
// see http_context_extractor_config.MaskedUrlPath. The patterns that apply are chosen on the URL as it
// arrived, and matched on its path as it is written: percent-encoded, so that a delimiter encoded
// inside a name -- %2F, %3A -- stays inside it rather than ending the match there.
func (e *Extractor) maskUrlPath(urlStruct *schema.Url) {
	if urlStruct == nil || len(e.MaskedUrlPaths) == 0 {
		return
	}

	var patterns []*regexp.Regexp
	for _, entry := range e.MaskedUrlPaths {
		if entry == nil || entry.Pattern == nil {
			continue
		}
		if entry.Url != nil {
			if matches, _, _ := urlMatchesPattern(entry.Url, urlStruct); !matches {
				continue
			}
		}
		patterns = append(patterns, entry.Pattern)
	}
	if len(patterns) == 0 {
		return
	}

	// The path as it is written, from the URL written out in full where there is one: the decoded
	// path has lost which of its characters were encoded.
	writtenPath := ""
	maskFull := func(urlStr string) string {
		if urlStr == "" {
			return urlStr
		}

		// One that cannot be read cannot be vouched for, and goes whole, as a query that cannot be
		// read does.
		parsedUrl, err := url.Parse(urlStr)
		if err != nil {
			return maskedValue
		}

		escapedPath := parsedUrl.EscapedPath()
		maskedPath := maskPathMatches(patterns, escapedPath)
		if parsedUrl.Path == urlStruct.Path && writtenPath == "" {
			writtenPath = maskedPath
		}
		if maskedPath == escapedPath {
			return urlStr
		}

		decodedPath, err := url.PathUnescape(maskedPath)
		if err != nil {
			return maskedValue
		}
		parsedUrl.Path = decodedPath
		parsedUrl.RawPath = maskedPath

		return parsedUrl.String()
	}

	urlStruct.Full = maskFull(urlStruct.Full)
	urlStruct.Original = maskFull(urlStruct.Original)

	// The decoded field, from the path as written where a URL in full gave it, and otherwise
	// written again from itself.
	if writtenPath == "" {
		writtenPath = maskPathMatches(patterns, (&url.URL{Path: urlStruct.Path}).EscapedPath())
	}
	if decodedPath, err := url.PathUnescape(writtenPath); err == nil {
		urlStruct.Path = decodedPath
	} else {
		urlStruct.Path = maskedValue
	}
}

// maskPathMatches replaces what any of patterns matches in path with the masked value: each match
// whole, or what its first group matched where it has one. Every pattern is matched on the path as it
// was, and the spans merged before anything is replaced, so that one pattern's replacement can
// neither hide a match from another nor be matched itself.
func maskPathMatches(patterns []*regexp.Regexp, path string) string {
	type span struct{ start, end int }

	var spans []span
	for _, pattern := range patterns {
		for _, match := range pattern.FindAllStringSubmatchIndex(path, -1) {
			start, end := match[0], match[1]
			if len(match) >= 4 && match[2] >= 0 {
				start, end = match[2], match[3]
			}
			if end > start {
				spans = append(spans, span{start, end})
			}
		}
	}
	if len(spans) == 0 {
		return path
	}

	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })

	var builder strings.Builder
	last := 0
	for _, current := range spans {
		if current.end <= last {
			continue
		}
		if current.start < last {
			current.start = last
		} else {
			builder.WriteString(path[last:current.start])
			builder.WriteString(maskedValue)
		}
		last = current.end
	}
	builder.WriteString(path[last:])

	return builder.String()
}

// parseUrlString derives the schema URL a pattern is matched against from a URL written as a
// string, the way ParseHttp derives it from a request. A reported URL arrives as a string, and a
// pattern scoped by Domain or RegisteredDomain has to match it exactly as it matches a request.
func parseUrlString(raw string) *schema.Url {
	parsedUrl, err := url.Parse(raw)
	if err != nil {
		return nil
	}

	hostname := parsedUrl.Hostname()

	var port int
	if portString := parsedUrl.Port(); portString != "" {
		port, _ = strconv.Atoi(portString)
	}

	schemaUrl := &schema.Url{
		Domain:   hostname,
		Fragment: parsedUrl.Fragment,
		Full:     raw,
		Original: raw,
		Path:     parsedUrl.Path,
		Port:     port,
		Query:    parsedUrl.RawQuery,
		Scheme:   parsedUrl.Scheme,
	}

	if domainParts := domain_parts.New(hostname); domainParts != nil {
		schemaUrl.RegisteredDomain = domainParts.RegisteredDomain
		schemaUrl.Subdomain = domainParts.Subdomain
		schemaUrl.TopLevelDomain = domainParts.TopLevelDomain
	}

	return schemaUrl
}

// MaskUrlString applies the configured URL masks to a URL written as a string, returning it with
// the declared parameters and parts of its path replaced.
//
// Where only query parameters are masked, a URL carrying no query cannot carry one, which disposes
// of the empty string and of the sentinels a violation report uses in place of a URL -- "inline",
// "eval", "wasm-eval", "trusted-types-policy" -- without naming them.
func (e *Extractor) MaskUrlString(raw string) string {
	return e.maskUrlStringFor(raw, nil)
}

// MaskUrlStringInContext is MaskUrlString for a URL that may be relative to the request of the HTTP
// context ctx carries, such as the Location of a redirect Go's client refused, which it writes into
// its *url.Error as sent: a relative one is for the request's host, and is masked as the request's
// Location header is, by the masks scoped to that host as well as the unscoped ones.
func (e *Extractor) MaskUrlStringInContext(ctx context.Context, raw string) string {
	var requestUrl *schema.Url
	if ctx != nil {
		if httpContext, ok := ctx.Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext); ok && httpContext != nil {
			requestUrl = requestHostUrl(httpContext.Request)
		}
	}

	return e.maskUrlStringFor(raw, requestUrl)
}

// maskUrlStringFor is MaskUrlString with a URL that names no host taken as one for requestUrl's,
// where requestUrl is not nil.
func (e *Extractor) maskUrlStringFor(raw string, requestUrl *schema.Url) string {
	if e == nil || raw == "" || !e.masksUrls() || (e.masksOnlyQueries() && !strings.Contains(raw, "?")) {
		return raw
	}

	// One that cannot be read cannot be vouched for, and goes whole where a path is masked: which
	// host it is for and what its path says are unknowable. Where only queries are masked it is left
	// as it was, as it always has been.
	schemaUrl := parseUrlString(raw)
	if schemaUrl == nil {
		if e.masksOnlyQueries() {
			return raw
		}
		return maskedValue
	}

	inheritDomain(schemaUrl, requestUrl)
	e.maskUrl(schemaUrl)

	return schemaUrl.Full
}

// requestHostUrl is the schema URL of the host a request is for, which is all a URL relative to it
// takes from it; nil where it names none. An outgoing request names it in its URL, an incoming one
// in its Host.
func requestHostUrl(request *http.Request) *schema.Url {
	if request == nil {
		return nil
	}

	host := request.Host
	if request.URL != nil && request.URL.Host != "" {
		host = request.URL.Host
	}
	if host == "" {
		return nil
	}

	return parseUrlString("//" + host)
}

// inheritDomain makes a URL that names no host one for requestUrl's, so that the masks scoped to it
// match; a nil requestUrl leaves it as it is.
func inheritDomain(schemaUrl *schema.Url, requestUrl *schema.Url) {
	if schemaUrl == nil || schemaUrl.Domain != "" || requestUrl == nil {
		return
	}

	schemaUrl.Domain = requestUrl.Domain
	schemaUrl.RegisteredDomain = requestUrl.RegisteredDomain
	schemaUrl.Subdomain = requestUrl.Subdomain
	schemaUrl.TopLevelDomain = requestUrl.TopLevelDomain
}

// maskUrlStringPointer is the same for an optional field, which a report uses for the members a
// browser may leave out. A nil stays nil: the field was absent, and saying otherwise would report
// something the browser did not send.
func (e *Extractor) maskUrlStringPointer(raw *string) *string {
	if raw == nil {
		return nil
	}

	masked := e.MaskUrlString(*raw)

	return &masked
}

// urlInTextPattern finds the URLs written into a free-text message -- the one a violation report is
// logged under names the URL that was blocked.
var urlInTextPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)

// maskUrlsInText masks every URL appearing in a line of free text. A slog record's message is a
// plain field a handler can rewrite, unlike its attributes, so this is the only reach the extractor
// has into what a message says.
func (e *Extractor) maskUrlsInText(text string) string {
	if text == "" || !e.masksUrls() || (e.masksOnlyQueries() && !strings.Contains(text, "?")) {
		return text
	}

	return urlInTextPattern.ReplaceAllStringFunc(text, e.MaskUrlString)
}

// MaskText masks every URL a line of text is written with, as a record's message is masked: an
// error's message and the values it carries are text of that kind, and a request that never reached
// its server fails with the URL it was for in its message -- the Go client writes it there.
func (e *Extractor) MaskText(text string) string {
	if e == nil {
		return text
	}

	return e.maskUrlsInText(text)
}

// urlHeaders are the headers whose value is a URL, or the path and query of one, naming the request
// or where it leads: what a proxy in front says the request was before it passed it on, and where a
// response sends the client. Firebase Hosting writes X-Forwarded-Url; the others are the names other
// proxies give the same. The request's masked parameters are in them as they are in its URL.
var urlHeaders = []string{
	"X-Forwarded-Url",
	"X-Forwarded-Uri",
	"X-Original-Url",
	"X-Original-Uri",
	"X-Rewrite-Url",
	"X-Envoy-Original-Path",
	"Location",
	"Content-Location",
}

// maskUrlHeaders returns the header with the masked parameters masked in every URL it carries, as
// a copy, or the header itself where none needed masking: it is the request's or response's own,
// which the log does not get to change.
//
// A relative value -- a proxy writes the path and query without the host -- is matched as if on the
// request's host, so that a pattern scoped to a domain applies to it as it does to the request.
func (e *Extractor) maskUrlHeaders(header http.Header, requestUrl *schema.Url) http.Header {
	if len(header) == 0 || !e.masksUrls() {
		return header
	}

	var masked http.Header
	for _, name := range urlHeaders {
		key := http.CanonicalHeaderKey(name)
		values := header[key]

		var maskedValues []string
		for i, value := range values {
			maskedUrl := e.maskUrlHeaderValue(value, requestUrl)
			if maskedUrl == value {
				continue
			}

			if maskedValues == nil {
				maskedValues = make([]string, len(values))
				copy(maskedValues, values)
			}
			maskedValues[i] = maskedUrl
		}
		if maskedValues == nil {
			continue
		}

		if masked == nil {
			// Shallow: a value is replaced by a slice of its own, never written into.
			masked = make(http.Header, len(header))
			maps.Copy(masked, header)
		}
		masked[key] = maskedValues
	}

	if masked == nil {
		return header
	}

	return masked
}

// maskUrlHeaderValue masks one URL-bearing header value. One that does not parse is replaced
// whole, on the reading the query masking takes of a query it cannot read: nothing can vouch for
// what it holds.
func (e *Extractor) maskUrlHeaderValue(raw string, requestUrl *schema.Url) string {
	if e.masksOnlyQueries() && !strings.Contains(raw, "?") {
		return raw
	}

	schemaUrl := parseUrlString(raw)
	if schemaUrl == nil {
		return maskedValue
	}

	inheritDomain(schemaUrl, requestUrl)
	e.maskUrl(schemaUrl)

	return schemaUrl.Full
}

type Extractor struct {
	ReplaceableMessages map[string]struct{}
	MaskedUrlParams     []*schema.Url
	// MaskedUrlPaths are the parts of URL paths that are not for the log; see
	// http_context_extractor_config.MaskedUrlPath.
	MaskedUrlPaths         []*http_context_extractor_config.MaskedUrlPath
	MaskedHeaders          []*http_context_extractor_config.MaskedHeader
	MaskedRequestBodyUrls  []*schema.Url
	MaskedResponseBodyUrls []*schema.Url
	// MaskedRequestBodyFields and MaskedResponseBodyFields mask fields of a body rather than the
	// whole of it; a body also matched by a whole-body mask is masked whole.
	MaskedRequestBodyFields  []*http_context_extractor_config.MaskedBodyFields
	MaskedResponseBodyFields []*http_context_extractor_config.MaskedBodyFields
	// BodyLimit is how much of a body is rendered; one that is not positive is
	// schemaUtils.DefaultBodyLimit.
	BodyLimit int
}

func (e *Extractor) headersToMaskForUrl(u *schema.Url) map[string]struct{} {
	if len(e.MaskedHeaders) == 0 {
		return nil
	}

	var result map[string]struct{}
	for _, entry := range e.MaskedHeaders {
		if entry == nil || len(entry.Headers) == 0 {
			continue
		}
		if entry.Url != nil {
			if u == nil {
				continue
			}
			if matches, _, _ := urlMatchesPattern(entry.Url, u); !matches {
				continue
			}
		}
		for _, h := range entry.Headers {
			if result == nil {
				result = make(map[string]struct{})
			}
			result[http.CanonicalHeaderKey(h)] = struct{}{}
		}
	}
	return result
}

// maskCspViolationBody returns a copy of a violation body with every URL it names masked.
func (e *Extractor) maskCspViolationBody(body *csp.CSPViolationReportBody) *csp.CSPViolationReportBody {
	if body == nil {
		return nil
	}

	masked := *body
	masked.DocumentURL = e.MaskUrlString(body.DocumentURL)
	masked.BlockedURL = e.MaskUrlString(body.BlockedURL)
	masked.Referrer = e.maskUrlStringPointer(body.Referrer)
	masked.SourceFile = e.maskUrlStringPointer(body.SourceFile)

	return &masked
}

// maskIntegrityViolationBody is the same for an integrity violation.
func (e *Extractor) maskIntegrityViolationBody(
	body *integrity_policy.IntegrityViolationReportBody,
) *integrity_policy.IntegrityViolationReportBody {
	if body == nil {
		return nil
	}

	masked := *body
	masked.DocumentUrl = e.MaskUrlString(body.DocumentUrl)
	masked.BlockedUrl = e.MaskUrlString(body.BlockedUrl)

	return &masked
}

// maskConnectionAllowlistViolationBody is the same for a connection allowlist violation. The
// allowlist is the service's own header, and holds patterns rather than URLs.
func (e *Extractor) maskConnectionAllowlistViolationBody(
	body *connection_allowlist.ConnectionAllowlistViolationReportBody,
) *connection_allowlist.ConnectionAllowlistViolationReportBody {
	if body == nil {
		return nil
	}

	masked := *body
	masked.Url = e.MaskUrlString(body.Url)
	masked.Connection = e.MaskUrlString(body.Connection)

	return &masked
}

// maskReports copies a batch of reports, masking the document URL each one names and whatever URLs
// its body names, the latter through the given function.
func maskReports[T any](
	e *Extractor,
	reports []*reporting_api.Report[T],
	maskBody func(T) T,
) []*reporting_api.Report[T] {
	if len(reports) == 0 {
		return reports
	}

	masked := make([]*reporting_api.Report[T], len(reports))
	for index, report := range reports {
		if report == nil {
			continue
		}

		maskedReport := *report
		maskedReport.URL = e.MaskUrlString(report.URL)
		maskedReport.Body = maskBody(report.Body)
		masked[index] = &maskedReport
	}

	return masked
}

// maskReporting returns a copy of what a browser reported, with every URL in it masked.
//
// A copy, never the original: ParseHttpContext takes the reporting straight off the HTTP context by
// pointer, and that context belongs to the request, which is logged again by the access line the
// mux writes when it is done. Masking in place would reach back into request state.
func (e *Extractor) maskReporting(reporting *schema.HttpReporting) *schema.HttpReporting {
	if reporting == nil || !e.masksUrls() {
		return reporting
	}

	masked := &schema.HttpReporting{
		CspViolations:       maskReports(e, reporting.CspViolations, e.maskCspViolationBody),
		IntegrityViolations: maskReports(e, reporting.IntegrityViolations, e.maskIntegrityViolationBody),
		ConnectionAllowlistViolations: maskReports(
			e,
			reporting.ConnectionAllowlistViolations,
			e.maskConnectionAllowlistViolationBody,
		),
	}

	// The envelope the deprecated report-uri directive posts, which names the same URLs under the
	// hyphenated spelling the previous specification gave them.
	if envelope := reporting.CspReport; envelope != nil {
		maskedEnvelope := *envelope
		if report := envelope.CspReport; report != nil {
			maskedReport := *report
			maskedReport.DocumentURI = e.MaskUrlString(report.DocumentURI)
			maskedReport.BlockedUri = e.MaskUrlString(report.BlockedUri)
			maskedReport.Referrer = e.maskUrlStringPointer(report.Referrer)
			maskedReport.SourceFile = e.maskUrlStringPointer(report.SourceFile)
			maskedEnvelope.CspReport = &maskedReport
		}
		masked.CspReport = &maskedEnvelope
	}

	return masked
}

func (e *Extractor) Handle(ctx context.Context, record *slog.Record) error {
	if record == nil {
		return nil
	}

	// The request's id goes inside the http object the HTTP context is written as, when there is one:
	// added as a group of its own beside it, http would be a name twice on the line, which a handler
	// that does not merge groups writes as it is.
	requestId, hasRequestId := ctx.Value(altshiftHttpContext.RequestIdContextKey).(string)
	defer func() {
		if hasRequestId {
			record.Add(slog.Group("http", slog.Group("request", slog.String("id", requestId))))
		}
	}()

	if httpContext, ok := ctx.Value(altshiftHttpContext.HttpContextContextKey).(*altshiftHttpTypes.HttpContext); ok && httpContext != nil {
		if httpContext.User == nil {
			if request := httpContext.Request; request != nil {
				if requestHeader := request.Header; requestHeader != nil {
					httpContext.User = extractUnverifiedUser(requestHeader)
				}
			}
		}

		// A record marked to go without the bodies is written from a copy that has none, the
		// HTTP context being the request's own rather than the record's to change.
		if altshiftHttpContext.BodiesOmitted(ctx) && (httpContext.RequestBody != nil || httpContext.ResponseBody != nil) {
			withoutBodies := *httpContext
			withoutBodies.RequestBody = nil
			withoutBodies.ResponseBody = nil
			httpContext = &withoutBodies
		}

		base, err := schemaUtils.ParseHttpContextWithBodyLimit(httpContext, e.BodyLimit)
		if err != nil {
			return altshiftErrors.New(fmt.Errorf("parse http context: %w", err), httpContext)
		}

		if base != nil {
			if hasRequestId {
				if base.Http == nil {
					base.Http = &schema.Http{}
				}
				if base.Http.Request == nil {
					base.Http.Request = &schema.HttpRequest{}
				}
				base.Http.Request.Id = requestId
				hasRequestId = false
			}

			maskedHeaders := e.headersToMaskForUrl(base.Url)

			// The URL as it arrived, which the body masks are matched against as the header masks
			// are: a path mask may replace the very prefix a body mask names.
			var arrivedUrl *schema.Url
			if base.Url != nil {
				arrived := *base.Url
				arrivedUrl = &arrived
			}

			// Mask URL query parameters if configured. The declared parameters are masked
			// wherever a URL carrying them appears in the entry, not only in the URL of the
			// request itself: a page whose address is a credential hands that address to
			// everything it goes on to request, as the Referer, and to everything it reports.
			if e.masksUrls() {
				if baseUrl := base.Url; baseUrl != nil {
					e.maskUrl(baseUrl)
				}

				if ecsHttp := base.Http; ecsHttp != nil {
					if request := ecsHttp.Request; request != nil {
						if referrer := request.Referrer; referrer != "" {
							if masked := e.MaskUrlString(referrer); masked != referrer {
								request.Referrer = masked

								// The header line is rendered separately, from the request's own
								// headers, and would otherwise still carry what was just masked.
								if maskedHeaders == nil {
									maskedHeaders = make(map[string]struct{})
								}
								maskedHeaders[http.CanonicalHeaderKey("Referer")] = struct{}{}
							}
						}

						request.Reporting = e.maskReporting(request.Reporting)
					}
				}

				// Re-rendered last, so it reflects every masked field -- ParseHttpContext builds
				// the message from the unmasked URL and the unmasked referrer alike.
				base.Message = schemaUtils.MakeHttpMessage(base)
			}

			if baseUrl := arrivedUrl; baseUrl != nil && len(e.MaskedRequestBodyUrls) > 0 {
				if ecsHttp := base.Http; ecsHttp != nil {
					if request := ecsHttp.Request; request != nil {
						if body := request.Body; body != nil && body.Content != "" {
							for _, pattern := range e.MaskedRequestBodyUrls {
								if matches, _, _ := urlMatchesPattern(pattern, baseUrl); matches {
									body.Content = maskedValue
									break
								}
							}
						}
					}
				}
			}

			if baseUrl := arrivedUrl; baseUrl != nil && len(e.MaskedResponseBodyUrls) > 0 {
				if ecsHttp := base.Http; ecsHttp != nil {
					if response := ecsHttp.Response; response != nil {
						if body := response.Body; body != nil && body.Content != "" {
							for _, pattern := range e.MaskedResponseBodyUrls {
								if matches, _, _ := urlMatchesPattern(pattern, baseUrl); matches {
									body.Content = maskedValue
									break
								}
							}
						}
					}
				}
			}

			// After the whole-body masks, which a body they masked is no longer anything to read.
			if baseUrl := arrivedUrl; baseUrl != nil && base.Http != nil {
				if request := base.Http.Request; request != nil && request.Body != nil && len(e.MaskedRequestBodyFields) > 0 {
					var contentType string
					if httpRequest := httpContext.Request; httpRequest != nil {
						contentType = httpRequest.Header.Get("Content-Type")
					}
					request.Body.Content = maskBodyFields(e.MaskedRequestBodyFields, baseUrl, request.Body.Content, contentType)
				}
				if response := base.Http.Response; response != nil && response.Body != nil && len(e.MaskedResponseBodyFields) > 0 {
					var contentType string
					if httpResponse := httpContext.Response; httpResponse != nil {
						contentType = httpResponse.Header.Get("Content-Type")
					}
					response.Body.Content = maskBodyFields(e.MaskedResponseBodyFields, baseUrl, response.Body.Content, contentType)
				}
			}

			if request := httpContext.Request; request != nil {
				requestHost := request.Host
				requestHeader := request.Header

				if len(requestHeader) > 0 || requestHost != "" {
					if base.Http == nil {
						base.Http = &schema.Http{}
					}

					if base.Http.Request == nil {
						base.Http.Request = &schema.HttpRequest{}
					}

					base.Http.Request.HttpHeaders = &schema.HttpHeaders{
						Normalized: extractNormalizedHeaders(requestHost, e.maskUrlHeaders(requestHeader, base.Url), maskedHeaders),
					}

					// What a load balancer in front says of the client and the connection it made, where it
					// is trusted to have said it and named the client; the client wrote the headers otherwise.
					if httpContext.TrustClientHeaders {
						recordClientHeaders(base, requestHeader)
					}

					// TODO: Add community id for client + server; protocol can be inferred based on HTTP version header.
				}
			}

			if response := httpContext.Response; response != nil {
				if responseHeader := response.Header; responseHeader != nil {
					if base.Http == nil {
						base.Http = &schema.Http{}
					}

					if base.Http.Response == nil {
						base.Http.Response = &schema.HttpResponse{}
					}

					base.Http.Response.HttpHeaders = &schema.HttpHeaders{
						Normalized: extractNormalizedHeaders("", e.maskUrlHeaders(responseHeader, base.Url), maskedHeaders),
					}
				}
			}

			ecsNetwork := base.Network
			if ecsNetwork == nil {
				base.Network = &schema.Network{}
				ecsNetwork = base.Network
			}

			if utils.IsNil(httpContext.LocalAddr) {
				ecsNetwork.Direction = "ingress"
			} else {
				ecsNetwork.Direction = "egress"
			}

			if e.ReplaceableMessages != nil {
				if _, ok := e.ReplaceableMessages[record.Message]; ok {
					record.Message = base.Message
				}
			}

			// A message the caller wrote is not built from the URL and so escapes the masking
			// above -- the one a violation report is logged under names the URL that was blocked.
			// The message is a plain field; a record's attributes cannot be rewritten this way,
			// which is why this reaches only what a message says.
			record.Message = e.maskUrlsInText(record.Message)

			base.Message = ""

			// Anything a client sent may be in here -- a header, a path, a user agent -- and
			// none of it is bound to be UTF-8; a string that is not is mangled rather than
			// failing the entry.
			baseMap, err := altshiftJson.ObjectToMap(base, jsontext.AllowInvalidUTF8(true))
			if err != nil {
				return altshiftErrors.New(fmt.Errorf("object to map: %w", err), base)
			}

			record.Add(altshiftLog.AttrsFromMap(baseMap)...)
		}
	}

	return nil
}

// writableTarget returns *target to be written to: made where there is none, and copied where it is
// the connection's own end, so that what a header says of the client or the server is not written
// over what the connection says of its peer or of itself.
func writableTarget(target **schema.Target, connection *schema.Target) *schema.Target {
	switch *target {
	case nil:
		*target = &schema.Target{}
	case connection:
		copied := *connection
		if geo := connection.Geo; geo != nil {
			copiedGeo := *geo
			copied.Geo = &copiedGeo
		}
		*target = &copied
	}

	return *target
}

// recordClientHeaders records what a load balancer in front says of the client and the connection
// it made -- the client's port and location, the TLS fingerprints of its handshake, the port it
// connected to -- in the client, the server and the TLS fields. A header is believed as it is where
// it is on one line, and not at all where it is on more: the caller is to call it only where the
// load balancer replaces what the client sent, which leaves one line. X-Client-Geo-Location is not
// read: the load balancer does not set it, so it is the client's to write even there.
func recordClientHeaders(base *schema.Base, requestHeader http.Header) {
	if base == nil {
		return
	}

	var (
		clientCityName       = forwarded_headers.ClientHeader(requestHeader, "X-Client-Geo-City-Name")
		clientCountryIsoCode = forwarded_headers.ClientHeader(requestHeader, "X-Client-Geo-Country-Iso-Code")
		clientRegionIsoCode  = forwarded_headers.ClientHeader(requestHeader, "X-Client-Geo-Region-Iso-Code")
		clientPort           = forwarded_headers.ClientHeader(requestHeader, "X-Client-Port")
		clientTlsJa3         = forwarded_headers.ClientHeader(requestHeader, "X-Tls-Ja3-Fingerprint")
		clientTlsJa4         = forwarded_headers.ClientHeader(requestHeader, "X-Tls-Ja4-Fingerprint")
		serverPort           = forwarded_headers.ClientHeader(requestHeader, "X-Server-Port")
	)

	if clientPort != "" {
		if clientPortInt, err := strconv.Atoi(clientPort); err == nil && clientPortInt > 0 {
			writableTarget(&base.Client, base.Source).Port = clientPortInt
		}
	}

	if utils.AnyNonZero(clientCityName, clientCountryIsoCode, clientRegionIsoCode) {
		ecsClient := writableTarget(&base.Client, base.Source)

		ecsClientGeo := ecsClient.Geo
		if ecsClientGeo == nil {
			ecsClient.Geo = &schema.Geo{}
			ecsClientGeo = ecsClient.Geo
		}

		if clientCityName != "" {
			ecsClientGeo.CityName = clientCityName
		}

		if clientCountryIsoCode != "" {
			ecsClientGeo.CountryIsoCode = clientCountryIsoCode

			if countryName := iso3166.CountryName(clientCountryIsoCode); countryName != "" {
				ecsClientGeo.CountryName = countryName
			}
		}

		if clientRegionIsoCode != "" {
			ecsClientGeo.RegionIsoCode = clientRegionIsoCode
		}
	}

	if utils.AnyNonZero(clientTlsJa3, clientTlsJa4) {
		ecsTls := base.Tls
		if ecsTls == nil {
			base.Tls = &schema.Tls{}
			ecsTls = base.Tls
		}

		ecsTlsClient := ecsTls.Client
		if ecsTlsClient == nil {
			ecsTls.Client = &schema.TlsClient{}
			ecsTlsClient = ecsTls.Client
		}

		if clientTlsJa3 != "" {
			ecsTlsClient.Ja3 = clientTlsJa3
		}

		if clientTlsJa4 != "" {
			ecsTlsClient.Ja4 = clientTlsJa4
		}
	}

	if serverPort != "" {
		if serverPortInt, err := strconv.Atoi(serverPort); err == nil && serverPortInt > 0 {
			writableTarget(&base.Server, base.Destination).Port = serverPortInt
		}
	}
}

func New(options ...http_context_extractor_config.Option) *Extractor {
	config := http_context_extractor_config.New(options...)

	var messagesMap map[string]struct{}
	if len(config.ReplaceableMessages) > 0 {
		messagesMap = make(map[string]struct{}, len(config.ReplaceableMessages))
		for _, msg := range config.ReplaceableMessages {
			messagesMap[msg] = struct{}{}
		}
	}

	return &Extractor{
		ReplaceableMessages:      messagesMap,
		MaskedUrlParams:          config.MaskedUrlParams,
		MaskedUrlPaths:           config.MaskedUrlPaths,
		MaskedHeaders:            config.MaskedHeaders,
		MaskedRequestBodyUrls:    config.MaskedRequestBodyUrls,
		MaskedResponseBodyUrls:   config.MaskedResponseBodyUrls,
		MaskedRequestBodyFields:  config.MaskedRequestBodyFields,
		MaskedResponseBodyFields: config.MaskedResponseBodyFields,
		BodyLimit:                config.BodyLimit,
	}
}
