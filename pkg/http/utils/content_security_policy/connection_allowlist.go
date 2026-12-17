package content_security_policy

import (
	"slices"
	"strings"

	"github.com/altshiftab/utils_go/pkg/http/types/connection_allowlist"
	csp "github.com/altshiftab/utils_go/pkg/http/types/content_security_policy"
)

const (
	selfKeyword = "self"
	httpScheme  = "http"
	httpsScheme = "https"
)

// The directives whose sources say who may reach the document rather than what the document may
// reach, and the one that says what its relative addresses are read against.
var directivesOfNoConnection = []string{"frame-ancestors", "base-uri"}

// What a URL pattern reads as syntax, and a path may hold as itself.
const urlPatternSyntaxCharacters = `\:(){}*+?`

// connectionScheme is the scheme a connection under the given one is checked as: a browser checks a
// WebSocket as the HTTP request that opens it. It is empty for a scheme nothing is connected under,
// such as blob and data, which an allowlist does not concern.
func connectionScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case httpScheme, "ws":
		return httpScheme
	case httpsScheme, "wss":
		return httpsScheme
	}

	return ""
}

func escapeUrlPatternPath(path string) string {
	var builder strings.Builder
	for index := range len(path) {
		if strings.IndexByte(urlPatternSyntaxCharacters, path[index]) >= 0 {
			builder.WriteByte('\\')
		}
		builder.WriteByte(path[index])
	}

	return builder.String()
}

// hostSourcePattern is the URL pattern that matches what the host source does, or the empty string
// where the source names nothing to connect to.
func hostSourcePattern(hostSource *csp.HostSource) string {
	if hostSource == nil || hostSource.Host == "" {
		return ""
	}

	// A source that names no scheme matches the document's own, which is taken to be HTTPS.
	scheme := httpsScheme
	if hostSource.Scheme != "" {
		scheme = connectionScheme(hostSource.Scheme)
		if scheme == "" {
			return ""
		}
	}

	// A pattern rather than a URL: its host may hold a wildcard, and its path what a URL would escape.
	pattern := scheme + "://" + hostSource.Host //nolint:urlconcat // A URL pattern, which url.URL would escape.
	if hostSource.PortString != "" {
		pattern += ":" + hostSource.PortString
	}

	// A pattern that names no path matches every path, as a source that names none does. A source's
	// path that ends in a slash is everything beneath it, and any other is that path alone.
	if path := hostSource.Path; path != "" && path != "/" {
		pattern += escapeUrlPatternPath(path)
		if strings.HasSuffix(path, "/") {
			pattern += "*"
		}
	}

	return pattern
}

// ConnectionAllowlist is the connection allowlist that lets a document reach what the policy does:
// its own origin where a directive names 'self', and each host a directive names, as a URL pattern.
// A document served with both is then refused nothing by the allowlist that its policy lets through,
// and is refused by it what a policy has no directive for -- a navigation, a DNS prefetch, WebRTC.
//
// Where a document navigates is not something a policy says, apart from where its forms post. The
// places a document links to on other origins are the caller's to add to Patterns.
//
// A scheme source of a network scheme, such as https:, becomes a pattern for every host under it,
// and a WebSocket source the HTTP one a browser checks the connection as. Redirects and WebRTC are
// left refused, the policy saying nothing an allowlist could take either from. A nil policy gives an
// allowlist of nothing.
func ConnectionAllowlist(policy *csp.ContentSecurityPolicy) *connection_allowlist.ConnectionAllowlist {
	allowlist := &connection_allowlist.ConnectionAllowlist{}
	if policy == nil {
		return allowlist
	}

	for _, directive := range policy.Directives {
		if directive == nil || slices.Contains(directivesOfNoConnection, directive.GetName()) {
			continue
		}

		sourceDirective, ok := directive.(csp.SourceDirectiveI)
		if !ok {
			continue
		}

		for _, source := range sourceDirective.GetSources() {
			var pattern string

			switch typedSource := source.(type) {
			case *csp.KeywordSource:
				if typedSource != nil && typedSource.Keyword == selfKeyword {
					allowlist.ResponseOrigin = true
				}
			case *csp.HostSource:
				pattern = hostSourcePattern(typedSource)
			case *csp.SchemeSource:
				if typedSource != nil {
					if scheme := connectionScheme(typedSource.Scheme); scheme != "" {
						pattern = scheme + "://*" //nolint:urlconcat // A URL pattern for every host.
					}
				}
			}

			if pattern != "" && !slices.Contains(allowlist.Patterns, pattern) {
				allowlist.Patterns = append(allowlist.Patterns, pattern)
			}
		}
	}

	return allowlist
}
