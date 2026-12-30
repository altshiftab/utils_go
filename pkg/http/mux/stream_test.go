package mux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	endpointPkg "github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
)

const (
	streamPath = "/stream"
	plainPath  = "/plain"
)

var errStreamSource = errors.New("the source failed")

// streamMux serves a GET of streamPath with the response respond returns.
func streamMux(respond func() *muxResponse.Response) *Mux {
	return New(&endpointPkg.Endpoint{
		Path:   streamPath,
		Method: http.MethodGet,
		Public: true,
		Handler: func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
			return respond(), nil
		},
	})
}

// chunks streams the chunks given, then fails with err if it is not nil.
func chunks(err error, bodies ...string) func(yield func([]byte, error) bool) {
	return func(yield func([]byte, error) bool) {
		for _, body := range bodies {
			if !yield([]byte(body), nil) {
				return
			}
		}

		if err != nil {
			yield(nil, err)
		}
	}
}

// TestMux_Stream covers what a client is told of a streamed response over a real connection: its
// length where it was given, the whole of it, and that it was cut short where it was.
func TestMux_Stream(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		method     string
		status     int
		length     int
		err        error
		bodies     []string
		http2      bool
		wantStatus int
		wantLength int64
		wantBody   string
		wantCut    bool
	}{
		{name: "whole, no length", bodies: []string{"abc", "def"}, wantStatus: http.StatusOK, wantLength: -1, wantBody: "abcdef"},
		{name: "whole, with a length", length: 6, bodies: []string{"abc", "def"}, wantStatus: http.StatusOK, wantLength: 6, wantBody: "abcdef"},
		{name: "whole, with a length and a status", status: http.StatusPartialContent, length: 6, bodies: []string{"abc", "def"}, wantStatus: http.StatusPartialContent, wantLength: 6, wantBody: "abcdef"},
		{name: "whole, over HTTP/2", http2: true, length: 6, bodies: []string{"abc", "def"}, wantStatus: http.StatusOK, wantLength: 6, wantBody: "abcdef"},
		{name: "cut, no length", bodies: []string{"abc"}, err: errStreamSource, wantStatus: http.StatusOK, wantLength: -1, wantBody: "abc", wantCut: true},
		{name: "cut, no length, with a status", status: http.StatusOK, bodies: []string{"abc"}, err: errStreamSource, wantStatus: http.StatusOK, wantLength: -1, wantBody: "abc", wantCut: true},
		{name: "cut, with a length", length: 6, bodies: []string{"abc"}, err: errStreamSource, wantStatus: http.StatusOK, wantLength: 6, wantBody: "abc", wantCut: true},
		{name: "cut, over HTTP/2", http2: true, bodies: []string{"abc"}, err: errStreamSource, wantStatus: http.StatusOK, wantLength: -1, wantBody: "abc", wantCut: true},
		{name: "an empty chunk first", bodies: []string{"", "abc", "", "def"}, wantStatus: http.StatusOK, wantLength: -1, wantBody: "abcdef"},
		{name: "an empty chunk first, with a status", status: http.StatusOK, bodies: []string{"", "abcdef"}, wantStatus: http.StatusOK, wantLength: -1, wantBody: "abcdef"},
		{name: "no chunks", wantStatus: http.StatusNoContent},
		{name: "head, an empty chunk first", method: http.MethodHead, length: 6, bodies: []string{"", "abcdef"}, wantStatus: http.StatusOK, wantLength: 6},
		{name: "head", method: http.MethodHead, length: 6, bodies: []string{"abc", "def"}, wantStatus: http.StatusOK, wantLength: 6},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewUnstartedServer(streamMux(func() *muxResponse.Response {
				response := &muxResponse.Response{StatusCode: testCase.status, BodyStreamer: chunks(testCase.err, testCase.bodies...)}
				if testCase.length != 0 {
					response.Headers = []*muxResponse.HeaderEntry{{Name: "Content-Length", Value: strconv.Itoa(testCase.length)}}
				}

				return response
			}))
			server.EnableHTTP2 = testCase.http2

			if testCase.http2 {
				server.StartTLS()
			} else {
				server.Start()
			}

			t.Cleanup(server.Close)

			got := fetchStream(t, server, testCase.method)

			if got.status != testCase.wantStatus || got.length != testCase.wantLength {
				t.Errorf("status %d, length %d; want %d, %d", got.status, got.length, testCase.wantStatus, testCase.wantLength)
			}

			if got.body != testCase.wantBody {
				t.Errorf("body %q, want %q", got.body, testCase.wantBody)
			}

			if (got.err != nil) != testCase.wantCut {
				t.Errorf("reading the body: %v; want an error: %t", got.err, testCase.wantCut)
			}
		})
	}
}

// fetched is a response as the client had it.
type fetched struct {
	status int
	length int64
	header http.Header
	body   string

	// err is what reading the body ended with, nil for a body taken as whole.
	err error
}

func fetchStream(t *testing.T, server *httptest.Server, method string) *fetched {
	t.Helper()

	return fetchPath(t, server, method, streamPath)
}

func fetchPath(t *testing.T, server *httptest.Server, method string, path string) *fetched {
	t.Helper()

	request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("do: %v", err)
	}

	if response == nil {
		t.Fatal("no response")
	}

	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)

	return &fetched{
		status: response.StatusCode,
		length: response.ContentLength,
		header: response.Header,
		body:   string(body),
		err:    err,
	}
}

// A stream that fails before anything was sent is answered with an error, which carries nothing of
// what the response would have said of its body.
func TestMux_StreamFailsAtOnce(t *testing.T) {
	t.Parallel()

	for _, status := range []int{0, http.StatusOK} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(streamMux(func() *muxResponse.Response {
				return &muxResponse.Response{
					StatusCode: status,
					Headers: []*muxResponse.HeaderEntry{
						{Name: "Content-Length", Value: "6"},
						{Name: "Content-Disposition", Value: "attachment"},
					},
					BodyStreamer: chunks(errStreamSource),
				}
			}))
			t.Cleanup(server.Close)

			got := fetchStream(t, server, http.MethodGet)

			if got.err != nil || got.status != http.StatusInternalServerError || len(got.body) <= 6 {
				t.Errorf("status %d, body %q, %v; want a problem of status 500, whole", got.status, got.body, got.err)
			}

			if disposition := got.header.Get("Content-Disposition"); disposition != "" {
				t.Errorf("Content-Disposition %q of the response not given", disposition)
			}
		})
	}
}

// wrappedWriter passes on what it wraps, as a middleware's does, and is no flusher itself.
type wrappedWriter struct {
	http.ResponseWriter
}

func (w *wrappedWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func TestMux_StreamThroughAWrappedWriter(t *testing.T) {
	t.Parallel()

	handler := streamMux(func() *muxResponse.Response {
		return &muxResponse.Response{BodyStreamer: chunks(nil, "abc", "def")}
	})

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		handler.ServeHTTP(&wrappedWriter{ResponseWriter: writer}, request)
	}))
	t.Cleanup(server.Close)

	if got := fetchStream(t, server, http.MethodGet); got.err != nil || got.status != http.StatusOK || got.body != "abcdef" {
		t.Errorf("status %d, body %q, %v; want the whole stream", got.status, got.body, got.err)
	}
}

// An error answered in the place of a response that could not be made carries none of its headers.
func TestMux_UnusableResponseLeavesNoHeaders(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(streamMux(func() *muxResponse.Response {
		return &muxResponse.Response{
			Headers: []*muxResponse.HeaderEntry{
				{Name: "Content-Length", Value: "6"},
				{Name: "Content-Type", Value: "not a type"},
			},
			Body: []byte("abcdef"),
		}
	}))
	t.Cleanup(server.Close)

	got := fetchStream(t, server, http.MethodGet)

	if got.err != nil || got.status != http.StatusInternalServerError || len(got.body) <= 6 || len(got.header.Values("Cache-Control")) != 1 {
		t.Errorf("status %d, body %q, %v, headers %v; want a problem of status 500, whole", got.status, got.body, got.err, got.header)
	}
}

// A HEAD request stops the stream at its first chunk, which lets it release what it holds.
func TestMux_StreamOfAHeadRequestIsStopped(t *testing.T) {
	t.Parallel()

	var yielded, released atomic.Int32

	server := httptest.NewServer(streamMux(func() *muxResponse.Response {
		return &muxResponse.Response{BodyStreamer: func(yield func([]byte, error) bool) {
			defer released.Add(1)

			for range 10 {
				yielded.Add(1)

				if !yield([]byte("abc"), nil) {
					return
				}
			}
		}}
	}))
	t.Cleanup(server.Close)

	if got := fetchStream(t, server, http.MethodHead); got.err != nil {
		t.Fatalf("read body: %v", got.err)
	}

	if yielded.Load() != 1 || released.Load() != 1 {
		t.Errorf("%d chunks asked for, %d times released; want 1 and 1", yielded.Load(), released.Load())
	}
}

// A stream cut within a vhost mux's mux leaves both with their done callbacks made, and is cut.
func TestVhostMux_StreamCut(t *testing.T) {
	t.Parallel()

	var inner, outer atomic.Int32

	served := streamMux(func() *muxResponse.Response {
		return &muxResponse.Response{BodyStreamer: chunks(errStreamSource, "abc")}
	})
	served.DoneCallback = func(context.Context) { inner.Add(1) }

	vhostMux := &VhostMux{HostToSpecification: map[string]*VhostMuxSpecification{"127.0.0.1": {Mux: served}}}
	vhostMux.DoneCallback = func(context.Context) { outer.Add(1) }

	server := httptest.NewServer(vhostMux)
	t.Cleanup(server.Close)

	if got := fetchStream(t, server, http.MethodGet); got.err == nil {
		t.Errorf("the cut stream was read as whole: %q", got.body)
	}

	if inner.Load() != 1 || outer.Load() != 1 {
		t.Errorf("done callbacks: %d inner, %d outer; want 1 and 1", inner.Load(), outer.Load())
	}
}

// A stream may be longer in coming than a client may be in taking it: between its chunks, and before
// it ends. Over HTTP/2 a deadline passed cuts the stream even with nothing being written.
func TestMux_StreamWriteTimeoutIsNotTheSources(t *testing.T) {
	t.Parallel()

	const timeout = 100 * time.Millisecond

	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2 %t", http2), func(t *testing.T) {
			t.Parallel()

			server := httptest.NewUnstartedServer(streamMux(func() *muxResponse.Response {
				return &muxResponse.Response{StreamWriteTimeout: timeout, BodyStreamer: func(yield func([]byte, error) bool) {
					for range 2 {
						if !yield([]byte("a"), nil) {
							return
						}

						time.Sleep(3 * timeout)
					}
				}}
			}))
			server.EnableHTTP2 = http2
			server.StartTLS()
			t.Cleanup(server.Close)

			if got := fetchStream(t, server, http.MethodGet); got.err != nil || got.body != "aa" {
				t.Errorf("body %q, %v; want the whole stream", got.body, got.err)
			}
		})
	}
}

// A client that leaves in the middle of a stream is not the server's error; a source that fails is.
//
//nolint:paralleltest // Swaps the default logger, which is global, to read what is logged.
func TestMux_StreamLeftIsNotAServerError(t *testing.T) {
	for _, leaves := range []bool{true, false} {
		t.Run(fmt.Sprintf("leaves %t", leaves), func(t *testing.T) {
			var buffer bytes.Buffer

			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buffer, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			served := make(chan struct{})
			first := make(chan struct{})

			handler := New(&endpointPkg.Endpoint{
				Path:   streamPath,
				Method: http.MethodGet,
				Public: true,
				Handler: func(request *http.Request, _ []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					return &muxResponse.Response{BodyStreamer: func(yield func([]byte, error) bool) {
						if !yield([]byte("a"), nil) {
							return
						}

						close(first)

						if leaves {
							<-request.Context().Done()
						}

						yield(nil, errStreamSource)
					}}, nil
				},
			})
			handler.DoneCallback = func(context.Context) { close(served) }

			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+streamPath, nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}

			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatalf("do: %v", err)
			}

			defer func() { _ = response.Body.Close() }()

			<-first

			// Only a client that leaves cancels before the stream is over: cancelled while the source fails, its
			// failure would be taken for the client's leaving.
			if leaves {
				cancel()
			}

			<-served

			if isError := strings.Contains(buffer.String(), `"level":"ERROR"`); isError == leaves {
				t.Errorf("logged as an error: %t; want %t: %s", isError, !leaves, buffer.String())
			}
		})
	}
}

// A client that stops reading is let go of once a chunk has waited its time, and one that reads is
// not, however long the stream as a whole takes; the connection then serves another request.
func TestMux_StreamWriteTimeout(t *testing.T) {
	t.Parallel()

	const timeout = 300 * time.Millisecond

	t.Run("a client that stops reading", func(t *testing.T) {
		t.Parallel()

		ended := make(chan struct{})
		chunk := bytes.Repeat([]byte("a"), 1<<20)

		server := httptest.NewServer(streamMux(func() *muxResponse.Response {
			return &muxResponse.Response{StreamWriteTimeout: timeout, BodyStreamer: func(yield func([]byte, error) bool) {
				defer close(ended)

				for yield(chunk, nil) {
					continue
				}
			}}
		}))
		t.Cleanup(server.Close)

		connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}

		defer func() { _ = connection.Close() }()

		if _, err := io.WriteString(connection, "GET "+streamPath+" HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatalf("write request: %v", err)
		}

		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatal("the stream was still held after ten seconds")
		}
	})

	t.Run("a client that reads", func(t *testing.T) {
		t.Parallel()

		handler := streamMux(func() *muxResponse.Response {
			return &muxResponse.Response{StreamWriteTimeout: timeout, BodyStreamer: func(yield func([]byte, error) bool) {
				for range 5 {
					time.Sleep(timeout / 3)

					if !yield([]byte("a"), nil) {
						return
					}
				}
			}}
		})
		handler.Add(&endpointPkg.Endpoint{
			Path:   plainPath,
			Method: http.MethodGet,
			Public: true,
			Handler: func(*http.Request, []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
				return &muxResponse.Response{Body: []byte("plain")}, nil
			},
		})

		// A client asks again over a new connection where the one it had fails it, so they are counted.
		var connections atomic.Int32

		server := httptest.NewUnstartedServer(handler)
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		}
		server.Start()
		t.Cleanup(server.Close)

		if got := fetchPath(t, server, http.MethodGet, streamPath); got.err != nil || got.body != "aaaaa" {
			t.Errorf("body %q, %v; want the whole stream", got.body, got.err)
		}

		// Past the last chunk's deadline, with the connection idle.
		time.Sleep(2 * timeout)

		if got := fetchPath(t, server, http.MethodGet, plainPath); got.err != nil || got.body != "plain" {
			t.Errorf("body %q, %v; want the plain response", got.body, got.err)
		}

		if got := connections.Load(); got != 1 {
			t.Errorf("%d connections, want the one to have served both", got)
		}
	})
}
