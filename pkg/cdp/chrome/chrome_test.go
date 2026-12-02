package chrome

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftTestingCmp "github.com/altshiftab/utils_go/pkg/testing/cmp"
)

func TestDevToolsEndpoint(t *testing.T) {
	t.Parallel()

	const endpoint = "ws://127.0.0.1:9444/devtools/browser/0c8f"

	testCases := []struct {
		name     string
		listenAt time.Duration
		body     string
		exit     bool
		expected string
		wantIs   error
	}{
		{name: "listening", body: `{"webSocketDebuggerUrl": "` + endpoint + `"}`, expected: endpoint},
		{name: "listening late", listenAt: 300 * time.Millisecond, body: `{"webSocketDebuggerUrl": "` + endpoint + `"}`, expected: endpoint},
		{name: "answering without an endpoint", body: `{}`, wantIs: context.DeadlineExceeded},
		{name: "answering with another scheme", body: `{"webSocketDebuggerUrl": "http://127.0.0.1:9444/"}`, wantIs: context.DeadlineExceeded},
		{name: "chrome gone first", exit: true, wantIs: ErrChromeExited},
		{name: "never listening", wantIs: context.DeadlineExceeded},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			// A server's port is bound here and kept, not taken free and bound later: another test, or any connection
			// made meanwhile, could be given it in between. Listening late is answering without an endpoint until then.
			var port int
			var listener net.Listener
			if testCase.body != "" {
				var err error
				listener, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatalf("listen: %v", err)
				}
				address, ok := listener.Addr().(*net.TCPAddr)
				if !ok || address == nil {
					t.Fatalf("listener address: %v", listener.Addr())
				}
				port = address.Port
			} else {
				var err error
				if port, err = FreePort(t.Context()); err != nil {
					t.Fatalf("free port: %v", err)
				}
			}
			exited := make(chan struct{})

			if listener != nil {
				listeningAt := time.Now().Add(testCase.listenAt)
				server := &http.Server{
					Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path != "/json/version" {
							http.NotFound(w, r)
							return
						}
						if time.Now().Before(listeningAt) {
							_, _ = w.Write([]byte(`{}`))
							return
						}
						_, _ = w.Write([]byte(testCase.body))
					}),
					ReadHeaderTimeout: time.Second,
				}
				t.Cleanup(func() { _ = server.Close() })
				go func() { _ = server.Serve(listener) }()
			}
			if testCase.exit {
				go func() {
					time.Sleep(100 * time.Millisecond)
					close(exited)
				}()
			}

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			got, err := DevToolsEndpoint(ctx, port, exited)
			if testCase.wantIs != nil {
				if !errors.Is(err, testCase.wantIs) {
					t.Fatalf("expected %v, got %v", testCase.wantIs, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("devtools endpoint: %v", err)
			}
			if got != testCase.expected {
				t.Errorf("unexpected endpoint: %q", got)
			}
		})
	}
}

func TestFreePort(t *testing.T) {
	t.Parallel()

	// Free means a listener can have it -- unless something is given it first, as FreePort says may happen, so one of a
	// few tries is enough.
	const tries = 3
	var err error
	for range tries {
		var port int
		port, err = FreePort(t.Context())
		if err != nil {
			t.Fatalf("free port: %v", err)
		}
		if port <= 0 || port > 65535 {
			t.Fatalf("unexpected port: %d", port)
		}

		var listener net.Listener
		listener, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			_ = listener.Close()
			return
		}
	}
	t.Fatalf("listen on a free port, %d tries: %v", tries, err)
}

// fakeTargets answers Target.createTarget and Target.attachToTarget.
type fakeTargets struct {
	targetId   string
	sessionId  string
	attachedTo string
	flatten    bool
}

func (f *fakeTargets) Call(_ context.Context, _ string, method string, params any, result any) error {
	var response any
	switch method {
	case "Target.createTarget":
		response = map[string]any{"targetId": f.targetId}
	case "Target.attachToTarget":
		values, _ := params.(map[string]any)
		f.attachedTo, _ = values["targetId"].(string)
		f.flatten, _ = values["flatten"].(bool)
		response = map[string]any{"sessionId": f.sessionId}
	}

	data, err := json.Marshal(response)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, result)
}

func TestNewPage(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		targets  *fakeTargets
		expected *Page
		wantErr  error
	}{
		{
			name:     "attached",
			targets:  &fakeTargets{targetId: "target-1", sessionId: "session-1"},
			expected: &Page{TargetId: "target-1", SessionId: "session-1"},
		},
		{name: "no target", targets: &fakeTargets{sessionId: "session-1"}, wantErr: empty_error.New("target id")},
		{name: "no session", targets: &fakeTargets{targetId: "target-1"}, wantErr: empty_error.New("session id")},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			page, err := NewPage(t.Context(), testCase.targets)
			if testCase.wantErr != nil {
				altshiftTestingCmp.CompareErr(t, err, testCase.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("new page: %v", err)
			}
			if diff := altshiftTestingCmp.Diff(testCase.expected, page); diff != "" {
				t.Errorf("page mismatch (-expected +got):\n%s", diff)
			}
			if testCase.targets.attachedTo != testCase.expected.TargetId || !testCase.targets.flatten {
				t.Errorf("attached to %q, flatten %v", testCase.targets.attachedTo, testCase.targets.flatten)
			}
		})
	}

	_, err := NewPage(t.Context(), nil)
	altshiftTestingCmp.CompareErr(t, err, nil_error.New("caller"))

	_, err = (&Browser{}).NewPage(t.Context())
	altshiftTestingCmp.CompareErr(t, err, nil_error.New("browser connection"))
}

func TestLaunch(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		chromePath       string
		profileDirectory string
		wantErr          error
	}{
		{name: "no chrome", profileDirectory: t.TempDir(), wantErr: empty_error.New("chrome path")},
		{name: "no profile", chromePath: "google-chrome-stable", wantErr: empty_error.New("profile directory")},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := Launch(t.Context(), testCase.chromePath, testCase.profileDirectory)
			altshiftTestingCmp.CompareErr(t, err, testCase.wantErr)
		})
	}
}

// A binary that exits at once is reported as gone, not waited on.
func TestLaunchExited(t *testing.T) {
	t.Parallel()

	exits, err := exec.LookPath("true")
	if err != nil {
		t.Skipf("no true to stand in for a chrome that exits: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if _, err := Launch(ctx, exits, t.TempDir()); !errors.Is(err, ErrChromeExited) {
		t.Fatalf("expected chrome to have exited, got %v", err)
	}
}

// TestLaunchFlags: Launch starts Chrome with the container's flags, its
// sandbox off; LaunchDesktop without them, its sandbox kept. The stand-in
// writes the arguments it was given and exits.
func TestLaunchFlags(t *testing.T) {
	t.Parallel()

	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("no sh to stand in for chrome: %v", err)
	}
	testCases := []struct {
		name    string
		launch  func(ctx context.Context, chromePath string, profileDirectory string, flags ...string) (*Browser, error)
		sandbox bool
	}{
		{name: "in a container", launch: Launch},
		{name: "on a desktop", launch: LaunchDesktop, sandbox: true},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			directory := t.TempDir()
			recorded := filepath.Join(directory, "arguments")
			standIn := filepath.Join(directory, "chrome")
			script := "#!" + shell + "\nprintf '%s\\n' \"$@\" > '" + recorded + "'\n"
			//nolint:gosec // G306: the stand-in is run, so it must be executable.
			if err := os.WriteFile(standIn, []byte(script), 0o700); err != nil {
				t.Fatalf("write file: %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if _, err := testCase.launch(ctx, standIn, filepath.Join(directory, "profile"), "--extra"); !errors.Is(err, ErrChromeExited) {
				t.Fatalf("expected the stand-in to have exited, got %v", err)
			}
			data, err := os.ReadFile(recorded)
			if err != nil {
				t.Fatalf("read file: %v", err)
			}
			arguments := strings.Split(strings.TrimSpace(string(data)), "\n")
			for _, flag := range ContainerFlags {
				if slices.Contains(arguments, flag) == testCase.sandbox {
					t.Errorf("%s given: %v, the sandbox kept: %v", flag, !testCase.sandbox, testCase.sandbox)
				}
			}
			for _, flag := range append(slices.Clone(DesktopFlags), "--extra", "about:blank") {
				if !slices.Contains(arguments, flag) {
					t.Errorf("%s not given: %v", flag, arguments)
				}
			}
		})
	}
}

// Closing a browser that never started does nothing.
func TestCloseUnstarted(t *testing.T) {
	t.Parallel()

	(&Browser{}).Close(t.Context())
	var browser *Browser
	browser.Close(t.Context())
}
