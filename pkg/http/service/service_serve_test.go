package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftMux "github.com/altshiftab/utils_go/pkg/http/mux"
	muxErrors "github.com/altshiftab/utils_go/pkg/http/mux/errors"
	"github.com/altshiftab/utils_go/pkg/http/mux/types/endpoint"
	muxResponse "github.com/altshiftab/utils_go/pkg/http/mux/types/response"
	muxResponseError "github.com/altshiftab/utils_go/pkg/http/mux/types/response_error"
	"github.com/altshiftab/utils_go/pkg/http/service/service_config"
)

// get performs a request the linters accept: with a context, and closing the body.
func get(t *testing.T, url string) (string, error) {
	t.Helper()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	if response == nil {
		return "", nil_error.New("response")
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("response body close: %v", err)
		}
	}()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", err
	}

	return string(body), nil
}

// waitUntilServing waits for the service to answer at the address, so that a test that stops it can
// tell "it stopped" from "it had not started".
func waitUntilServing(t *testing.T, address string) {
	t.Helper()

	var err error
	for range 100 {
		if _, err = get(t, "http://"+address); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("the service never started serving: %v", err)
}

func listen(t *testing.T) net.Listener {
	t.Helper()

	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen config listen: %v", err)
	}

	return listener
}

func TestServeListenerFinishesRequestsBeingHandled(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})

	service, err := New(
		service_config.WithEndpoints(
			&endpoint.Endpoint{
				Path:   "/",
				Method: http.MethodGet,
				Public: true,
				Handler: func(_ *http.Request, _ []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					close(started)
					<-release
					return &muxResponse.Response{StatusCode: http.StatusOK, Body: []byte("finished")}, nil
				},
			},
		),
		service_config.WithShutdownTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	listener := listen(t)
	address := listener.Addr().String()

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	defer cancel()

	served := make(chan error, 1)
	go func() { served <- service.ServeListener(ctx, listener) }()

	responses := make(chan string, 1)
	go func() {
		body, err := get(t, "http://"+address)
		if err != nil {
			responses <- "error: " + err.Error()
			return
		}
		responses <- body
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the request was never handled")
	}

	// Asking the service to stop while a request is in flight must not end the request.
	cancel()
	close(release)

	select {
	case body := <-responses:
		if body != "finished" {
			t.Errorf("response: got %q, want %q", body, "finished")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request never finished")
	}

	select {
	case err := <-served:
		if err != nil {
			t.Errorf("serve listener: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serving never stopped")
	}
}

func TestServeListenerStopsAcceptingAfterBeingAskedToStop(t *testing.T) {
	t.Parallel()

	service, err := New(service_config.WithEndpoints(noContentEndpoint()), service_config.WithShutdownTimeout(time.Second))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	listener := listen(t)
	address := listener.Addr().String()

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	defer cancel()

	served := make(chan error, 1)
	go func() { served <- service.ServeListener(ctx, listener) }()

	waitUntilServing(t, address)

	cancel()

	select {
	case err := <-served:
		if err != nil {
			t.Errorf("serve listener: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serving never stopped")
	}

	if _, err := get(t, "http://"+address); err == nil {
		t.Error("the service still accepts requests")
	}
}

// TestServeListenerReportsShutdownTimeout verifies that a request that does not finish within the
// time it is given makes the shutdown report it, rather than the service stopping as though the
// request had finished.
func TestServeListenerReportsShutdownTimeout(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	service, err := New(
		service_config.WithEndpoints(
			&endpoint.Endpoint{
				Path:   "/",
				Method: http.MethodGet,
				Public: true,
				Handler: func(_ *http.Request, _ []byte) (*muxResponse.Response, *muxResponseError.ResponseError) {
					close(started)
					<-release
					return &muxResponse.Response{StatusCode: http.StatusNoContent}, nil
				},
			},
		),
		service_config.WithShutdownTimeout(100*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	listener := listen(t)
	address := listener.Addr().String()

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	defer cancel()

	served := make(chan error, 1)
	go func() { served <- service.ServeListener(ctx, listener) }()

	// The request is made without the testing helpers, which must not be reached from a goroutine
	// that outlives the test.
	go func() {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address, nil)
		if err != nil {
			return
		}

		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return
		}

		_ = response.Body.Close()
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the request was never handled")
	}

	cancel()

	select {
	case err := <-served:
		if err == nil {
			t.Fatal("serve listener: got no error, want one")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("serve listener: got %v, want a deadline exceeded error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serving never stopped")
	}
}

func TestServeListenerReportsServeErrors(t *testing.T) {
	t.Parallel()

	service, err := New(service_config.WithEndpoints(noContentEndpoint()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	listener := listen(t)
	if err := listener.Close(); err != nil {
		t.Fatalf("listener close: %v", err)
	}

	err = service.ServeListener(context.WithoutCancel(t.Context()), listener)
	if err == nil {
		t.Fatal("serve listener: got no error, want one")
	}
	if errors.Is(err, http.ErrServerClosed) {
		t.Errorf("serve listener: got %v", err)
	}
}

func TestServeListenerWithoutListener(t *testing.T) {
	t.Parallel()

	service, err := New(service_config.WithEndpoints(noContentEndpoint()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	if err := service.ServeListener(t.Context(), nil); err == nil {
		t.Error("serve listener: got no error, want one")
	}
}

func TestServeWithoutServer(t *testing.T) {
	t.Parallel()

	service := &Service{}

	if err := service.ServeContext(t.Context()); err == nil {
		t.Error("serve context: got no error, want one")
	}

	if err := service.ServeListener(t.Context(), listen(t)); err == nil {
		t.Error("serve listener: got no error, want one")
	}
}

func TestServeContextWithoutAddress(t *testing.T) {
	t.Parallel()

	service, err := New(service_config.WithEndpoints(noContentEndpoint()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	// An address is required rather than left to the standard library, whose empty address means
	// the privileged port 80 -- not something to bind by accident.
	if err := service.ServeContext(t.Context()); err == nil {
		t.Error("serve context: got no error, want one")
	}
}

func TestServeContextReportsListenErrors(t *testing.T) {
	t.Parallel()

	service, err := New(service_config.WithEndpoints(noContentEndpoint()), service_config.WithAddress("127.0.0.1:not-a-port"))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	if err := service.ServeContext(t.Context()); err == nil {
		t.Error("serve context: got no error, want one")
	}
}

func TestServeContextStopsWhenTheContextIsCancelled(t *testing.T) {
	t.Parallel()

	// The port is picked by the operating system and then given up, so that the service can listen
	// on it itself.
	listener := listen(t)
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("listener close: %v", err)
	}

	service, err := New(service_config.WithEndpoints(noContentEndpoint()), service_config.WithAddress(address))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	defer cancel()

	served := make(chan error, 1)
	go func() { served <- service.ServeContext(ctx) }()

	waitUntilServing(t, address)

	cancel()

	select {
	case err := <-served:
		if err != nil {
			t.Errorf("serve context: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serving never stopped")
	}
}

// TestServeStopsOnSignal verifies that the process being asked to stop stops the service, which is
// what Serve adds over ServeContext.
func TestServeStopsOnSignal(t *testing.T) {
	t.Parallel()

	listener := listen(t)
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("listener close: %v", err)
	}

	// SIGUSR1 stands in for the SIGTERM a supervisor sends, which the test process must not be
	// asked to handle for real.
	service, err := New(
		service_config.WithEndpoints(noContentEndpoint()),
		service_config.WithAddress(address),
		service_config.WithSignals(syscall.SIGUSR1),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	served := make(chan error, 1)
	go func() { served <- service.Serve() }()

	// Serve installs the signal handling before it starts listening, so a service that answers is
	// one whose handling is in place -- the signal cannot end the test process instead.
	waitUntilServing(t, address)

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatalf("syscall kill: %v", err)
	}

	select {
	case err := <-served:
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serving never stopped")
	}
}

// ungatedEndpoint is one that says it needs a credential with nothing to require one: what the mux's
// Validate refuses.
func ungatedEndpoint() *endpoint.Endpoint {
	ungated := noContentEndpoint()
	ungated.Path = "/ungated"
	ungated.Public = false
	return ungated
}

func TestServeRefusesAMuxThatIsNotOneToServe(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		// prepare makes the service one that is not to be served.
		prepare func(service *Service)
		// serve serves the service by one of the ways it is served, the listener being one nothing
		// else holds.
		serve func(ctx context.Context, service *Service, listener net.Listener) error
		// wantErr is what the refusal is; nil where it is an error made anew, matched by wantText.
		wantErr error
		// wantText is what the refusal says.
		wantText string
	}{
		{
			// Added after New has returned, as a service's owner adds its own.
			name:    "serve listener",
			prepare: func(service *Service) { service.Mux.Add(ungatedEndpoint()) },
			serve: func(ctx context.Context, service *Service, listener net.Listener) error {
				return service.ServeListener(ctx, listener)
			},
			wantErr: muxErrors.ErrEndpointWithoutAuthentication,
		},
		{
			// On an address that is taken, so that being refused for the mux rather than for the
			// address shows that the mux was asked before anything was listened on.
			name:    "serve context",
			prepare: func(service *Service) { service.Mux.Add(ungatedEndpoint()) },
			serve: func(ctx context.Context, service *Service, listener net.Listener) error {
				service.Server.Addr = listener.Addr().String()
				return service.ServeContext(ctx)
			},
			wantErr: muxErrors.ErrEndpointWithoutAuthentication,
		},
		{
			// The owner's vhosts in the mux's place, one of them with a mux that is not one to
			// serve: the service's own mux is, and it is not what the server serves.
			name: "a handler of the owner's that is not one to serve",
			prepare: func(service *Service) {
				vhostMux := &altshiftMux.VhostMux{HostToSpecification: map[string]*altshiftMux.VhostMuxSpecification{
					"a.example": {Mux: altshiftMux.New(ungatedEndpoint())},
				}}
				vhostMux.PatchHttpServer(service.Server)
				service.Server.TLSConfig = nil
			},
			serve: func(ctx context.Context, service *Service, listener net.Listener) error {
				return service.ServeListener(ctx, listener)
			},
			wantErr: muxErrors.ErrEndpointWithoutAuthentication,
		},
		{
			name: "a handler of the owner's that is not one to serve, and no mux",
			prepare: func(service *Service) {
				service.Mux = nil
				service.Server.Handler = &altshiftMux.VhostMux{}
			},
			serve: func(ctx context.Context, service *Service, listener net.Listener) error {
				return service.ServeListener(ctx, listener)
			},
			wantText: "host to mux specification",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service, err := New(service_config.WithEndpoints(noContentEndpoint()))
			if err != nil {
				t.Fatalf("new: %v", err)
			}
			testCase.prepare(service)

			listener := listen(t)
			t.Cleanup(func() { _ = listener.Close() })

			// A service that served would do so until the context ended, and then return no error:
			// the context ends by itself, so that serving shows as the wrong answer and not as a
			// test that never returns.
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			err = testCase.serve(ctx, service, listener)
			if err == nil || !strings.Contains(err.Error(), testCase.wantText) {
				t.Fatalf("got %v, want it to say %q", err, testCase.wantText)
			}
			if testCase.wantErr == nil {
				return
			}
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("got %v, want %v", err, testCase.wantErr)
			}
		})
	}
}

// A service with no mux, its server's handler being one that cannot say whether it is one to serve,
// is asked nothing and serves.
func TestServeWithoutAMuxAsksNothing(t *testing.T) {
	t.Parallel()

	service, err := New(service_config.WithEndpoints(noContentEndpoint()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	service.Mux = nil
	service.Server.Handler = http.HandlerFunc(func(responseWriter http.ResponseWriter, _ *http.Request) {
		_, _ = responseWriter.Write([]byte("served"))
	})

	if body, err := get(t, "http://"+serveListener(t, service)); err != nil || body != "served" {
		t.Errorf("got %q, %v, want the handler's answer", body, err)
	}
}

// What the service serves of its own accord and an endpoint given to it at the same path and method
// cannot both be served: New refuses the two together, naming the endpoint, rather than leaving the
// refusal to serving.
func TestNewRefusesAnEndpointAtOneOfItsOwnPaths(t *testing.T) {
	t.Parallel()

	own := noContentEndpoint()
	own.Path = "/robots.txt"

	service, err := New(service_config.WithEndpoints(noContentEndpoint(), own), service_config.WithRobotsTxt(true))
	if !errors.Is(err, muxErrors.ErrEndpointReplaced) {
		t.Fatalf("new: got %v, want %v", err, muxErrors.ErrEndpointReplaced)
	}
	if !strings.Contains(err.Error(), "GET /robots.txt") {
		t.Errorf("new: got %q, want it to name the endpoint", err)
	}
	if service != nil {
		t.Error("new: got a service with an error")
	}

	// Without the option the endpoint is the owner's to serve.
	if _, err := New(service_config.WithEndpoints(noContentEndpoint(), own)); err != nil {
		t.Errorf("new without the option: %v", err)
	}
}
