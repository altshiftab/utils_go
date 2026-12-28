package response

import (
	"iter"
	"time"
)

type HeaderEntry struct {
	Name      string
	Value     string
	Overwrite bool
}

type Response struct {
	StatusCode int
	Headers    []*HeaderEntry
	Body       []byte
	// BodyStreamer yields the body in chunks, in place of Body, each written and flushed as it comes. The
	// response carries a Content-Length header if it is given one, and is sent chunked otherwise. A stream
	// that yields an error, or cannot be written, has its connection cut, so that the client does not take
	// what it got for the whole.
	//
	// For a HEAD request the stream is stopped at its first chunk: what it holds must be let go of when
	// yield returns false.
	BodyStreamer iter.Seq2[[]byte, error]
	// StreamWriteTimeout is how long each chunk of BodyStreamer may take to be sent once it has come, in place
	// of the server's WriteTimeout, which is for a response as a whole. Zero leaves that as it is; with neither, a
	// client that stops reading holds the request for as long as it stays connected.
	StreamWriteTimeout time.Duration
	SensitiveBody      bool
	// InlineScriptHashes holds Content Security Policy hash sources (e.g.
	// "sha256-<base64>") of inline scripts occurring in the body, to be merged
	// into the effective script-src directive when responding.
	InlineScriptHashes []string
}
