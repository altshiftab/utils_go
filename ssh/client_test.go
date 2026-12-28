package ssh

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

var errUnknownKey = errors.New("unknown key")

// server is an sshd which admits one key and forwards connections.
type server struct {
	address  string
	endpoint *Endpoint
	options  *Options
	// private is the key admitted, as an agent takes it.
	private any
	// silent servers never answer a question whether they are there.
	silent bool
	// hangsUp servers end the connection when asked to forward one.
	hangsUp bool

	mutex       sync.Mutex
	connections []net.Conn
}

func newKey(t *testing.T) (any, ssh.Signer) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &private, signerOf(t, private)
}

func signerOf(t *testing.T, private any) ssh.Signer {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// newServer starts a server with some host keys, the first of which is in the known_hosts of its options.
func newServer(t *testing.T, silent bool, known ssh.Signer, others ...ssh.Signer) *server {
	t.Helper()
	private, client := newKey(t)
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if bytes.Equal(key.Marshal(), client.PublicKey().Marshal()) {
			return &ssh.Permissions{}, nil
		}
		return nil, errUnknownKey
	}}
	for _, key := range append(slices.Clone(others), known) {
		config.AddHostKey(key)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{address: listener.Addr().String(), private: private, silent: silent}
	line := knownhosts.Line([]string{knownhosts.Normalize(s.address)}, known.PublicKey())
	s.endpoint = &Endpoint{Address: s.address, User: "me"}
	s.options = &Options{KnownHosts: writeFile(t, "known_hosts", []byte(line+"\n")), Signers: []ssh.Signer{client}}
	t.Cleanup(func() { _ = listener.Close(); s.hangUp() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			s.mutex.Lock()
			s.connections = append(s.connections, connection)
			s.mutex.Unlock()
			go s.serve(connection, config)
		}
	}()
	return s
}

func (s *server) count() int {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return len(s.connections)
}

func (s *server) hangUp() {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, connection := range s.connections {
		_ = connection.Close()
	}
}

func (s *server) serve(connection net.Conn, config *ssh.ServerConfig) {
	established, channels, requests, err := ssh.NewServerConn(connection, config)
	if err != nil {
		_ = connection.Close()
		return
	}
	defer func() { _ = established.Close() }()
	go func() {
		for request := range requests {
			if !s.silent && request.WantReply {
				_ = request.Reply(false, nil)
			}
		}
	}()
	for requested := range channels {
		if s.hangsUp {
			return
		}
		go forward(requested)
	}
}

func forward(requested ssh.NewChannel) {
	var target struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if err := ssh.Unmarshal(requested.ExtraData(), &target); err != nil || requested.ChannelType() != "direct-tcpip" {
		_ = requested.Reject(ssh.UnknownChannelType, "forwarding only")
		return
	}
	connection, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", net.JoinHostPort(target.Host, strconv.Itoa(int(target.Port))))
	if err != nil {
		_ = requested.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	channel, requests, err := requested.Accept()
	if err != nil {
		_ = connection.Close()
		return
	}
	go ssh.DiscardRequests(requests)
	go func() {
		_, _ = io.Copy(connection, channel)
		_ = connection.Close()
	}()
	_, _ = io.Copy(channel, connection)
	_ = channel.Close()
}

// unusedAddress is one nothing listens on.
func unusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().String()
}

// hangingUp is an agent that lists its keys and hangs up when asked to sign.
type hangingUp struct {
	agent.Agent

	connection net.Conn
}

func (a *hangingUp) Sign(ssh.PublicKey, []byte) (*ssh.Signature, error) {
	_ = a.connection.Close()
	return nil, io.ErrClosedPipe
}

// serveAgent starts an agent that holds some keys, and returns its socket.
func serveAgent(t *testing.T, hangUp bool, keys ...any) string {
	t.Helper()
	keyring := agent.NewKeyring()
	for _, key := range keys {
		if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	socket := filepath.Join(t.TempDir(), "agent")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				served := keyring
				if hangUp {
					served = &hangingUp{Agent: keyring, connection: connection}
				}
				_ = agent.ServeAgent(served, connection)
				_ = connection.Close()
			}()
		}
	}()
	return socket
}

func TestDialAsksForTheKeyKnown(t *testing.T) {
	t.Parallel()
	_, first := newKey(t)
	elliptical, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	second := signerOf(t, elliptical)
	large, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	third := signerOf(t, large)
	testCases := []struct {
		name   string
		known  ssh.Signer
		others []ssh.Signer
	}{
		{"Ed25519", first, []ssh.Signer{second, third}},
		{"ECDSA", second, []ssh.Signer{first, third}},
		{"RSA", third, []ssh.Signer{first, second}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t, false, testCase.known, testCase.others...)
			client, err := Dial(t.Context(), s.endpoint, s.options)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDialFails(t *testing.T) {
	t.Parallel()
	_, hostKey := newKey(t)
	_, otherKey := newKey(t)
	s := newServer(t, false, hostKey)
	other := newServer(t, false, otherKey)
	elliptical, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	testCases := []struct {
		name     string
		endpoint *Endpoint
		options  *Options
		check    func(err error) bool
	}{
		{"no endpoint", nil, s.options, func(error) bool { return true }},
		{"a host that is not known", s.endpoint, &Options{KnownHosts: other.options.KnownHosts, Signers: s.options.Signers}, func(err error) bool {
			keyError, ok := errors.AsType[*knownhosts.KeyError](err)
			return ok && len(keyError.Want) == 0
		}},
		{"a host with another key", s.endpoint, &Options{
			KnownHosts: writeFile(t, "known_hosts", []byte(knownhosts.Line([]string{knownhosts.Normalize(s.address)}, otherKey.PublicKey()))),
			Signers:    s.options.Signers,
		}, func(err error) bool {
			keyError, ok := errors.AsType[*knownhosts.KeyError](err)
			return ok && len(keyError.Want) == 1
		}},
		{"a host with another kind of key", s.endpoint, &Options{
			KnownHosts: writeFile(t, "known_hosts", []byte(knownhosts.Line([]string{knownhosts.Normalize(s.address)}, signerOf(t, elliptical).PublicKey()))),
			Signers:    s.options.Signers,
		}, func(err error) bool {
			keyError, ok := errors.AsType[*knownhosts.KeyError](err)
			return ok && len(keyError.Want) == 1
		}},
		{"no known_hosts", s.endpoint, &Options{KnownHosts: filepath.Join(t.TempDir(), "none"), Signers: s.options.Signers}, func(err error) bool { return errors.Is(err, os.ErrNotExist) }},
		{"a key the host does not admit", s.endpoint, &Options{KnownHosts: s.options.KnownHosts, Signers: []ssh.Signer{otherKey}}, func(err error) bool { return strings.Contains(err.Error(), "unable to authenticate") }},
		{"no such agent", s.endpoint, &Options{KnownHosts: s.options.KnownHosts, AgentSocket: filepath.Join(t.TempDir(), "none")}, func(err error) bool { return errors.Is(err, ErrAgent) }},
		{"an agent with no keys", s.endpoint, &Options{KnownHosts: s.options.KnownHosts, AgentSocket: serveAgent(t, false)}, func(err error) bool { return errors.Is(err, ErrNoIdentity) }},
		{"an agent that hangs up", s.endpoint, &Options{KnownHosts: s.options.KnownHosts, AgentSocket: serveAgent(t, true, s.private)}, func(err error) bool { return errors.Is(err, ErrAgent) }},
		{"a host that is not there", &Endpoint{Address: unusedAddress(t)}, s.options, func(err error) bool {
			_, ok := errors.AsType[*net.OpError](err)
			return ok
		}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			client, err := Dial(t.Context(), testCase.endpoint, testCase.options)
			if err == nil {
				_ = client.Close()
				t.Fatal("connected")
			}
			if !testCase.check(err) {
				t.Fatalf("Dial() = %v", err)
			}
		})
	}
}

func TestDialWithAnAgent(t *testing.T) {
	t.Parallel()
	_, hostKey := newKey(t)
	s := newServer(t, false, hostKey)
	unrelated, _ := newKey(t)
	client, err := Dial(t.Context(), s.endpoint, &Options{KnownHosts: s.options.KnownHosts, AgentSocket: serveAgent(t, false, unrelated, s.private)})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDialWithoutAnAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	if _, err := Dial(t.Context(), &Endpoint{Address: "127.0.0.1:1"}, &Options{KnownHosts: writeFile(t, "known_hosts", nil)}); !errors.Is(err, ErrNoAgent) {
		t.Fatalf("Dial() = %v", err)
	}
}

func TestDialEndsWithItsContext(t *testing.T) {
	t.Parallel()
	// It takes the connection and never says a word.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	_, key := newKey(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = Dial(ctx, &Endpoint{Address: listener.Addr().String()}, &Options{KnownHosts: writeFile(t, "known_hosts", nil), Signers: []ssh.Signer{key}})
	if took := time.Since(started); !errors.Is(err, context.DeadlineExceeded) || took > handshakeTimeout/2 {
		t.Fatalf("Dial() = %v after %s", err, took)
	}
}

func TestAgentSigners(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	first, firstSigner := newKey(t)
	second, secondSigner := newKey(t)
	third, thirdSigner := newKey(t)
	socket := serveAgent(t, false, first, second, third)
	t.Setenv("SSH_AUTH_SOCK", socket)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"second.pub":          ssh.MarshalAuthorizedKey(secondSigner.PublicKey()),
		"second":              []byte("a private key, which is not one the agent knows"),
		"third":               ssh.MarshalAuthorizedKey(thirdSigner.PublicKey()),
		".ssh/id_ed25519.pub": ssh.MarshalAuthorizedKey(thirdSigner.PublicKey()),
	} {
		if err := os.WriteFile(filepath.Join(home, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	one, two, three := string(firstSigner.PublicKey().Marshal()), string(secondSigner.PublicKey().Marshal()), string(thirdSigner.PublicKey().Marshal())
	testCases := []struct {
		name     string
		endpoint *Endpoint
		want     []string
	}{
		{"all, that named first", &Endpoint{IdentityFiles: []string{"~/second.pub"}}, []string{two, one, three}},
		{"all, that of ssh's default first", &Endpoint{}, []string{three, one, two}},
		{"the public key named", &Endpoint{IdentityFiles: []string{"~/none", "~/second.pub"}, IdentitiesOnly: true}, []string{two}},
		{"the private key named", &Endpoint{IdentityFiles: []string{filepath.Join(home, "second")}, IdentitiesOnly: true}, []string{two}},
		{"two named, one of them twice", &Endpoint{IdentityFiles: []string{"~/third", "~/second", "~/third"}, IdentitiesOnly: true}, []string{three, two}},
		{"one the agent does not hold", &Endpoint{IdentityFiles: []string{"~/none"}, IdentitiesOnly: true}, nil},
		{"only those named, and none is", &Endpoint{IdentitiesOnly: true}, []string{three}},
	}
	for _, testCase := range testCases { //nolint:paralleltest // The environment is set.
		t.Run(testCase.name, func(t *testing.T) {
			connection, err := dialAgent(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = connection.Close() }()
			signers, err := agentSigners(connection, testCase.endpoint)
			if errors.Is(err, ErrNoIdentity) != (testCase.want == nil) {
				t.Fatalf("agentSigners() = %v", err)
			}
			var got []string
			for _, signer := range signers {
				got = append(got, string(signer.PublicKey().Marshal()))
			}
			if !slices.Equal(got, testCase.want) {
				t.Fatalf("agentSigners() = %q, want %q", got, testCase.want)
			}
		})
	}
}

// TestCloseDoesNotWaitForTheKeepAlive has one that is not due for an hour.
func TestCloseDoesNotWaitForTheKeepAlive(t *testing.T) {
	t.Parallel()
	_, hostKey := newKey(t)
	s := newServer(t, false, hostKey)
	s.endpoint.AliveInterval, s.endpoint.AliveCount = time.Hour, 3
	client, err := Dial(t.Context(), s.endpoint, s.options)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- client.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close() has not returned")
	}
}

func TestAlgorithmsOf(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		keyType string
		want    []string
	}{
		{ssh.KeyAlgoED25519, []string{ssh.KeyAlgoED25519}},
		{ssh.KeyAlgoRSA, []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.keyType, func(t *testing.T) {
			t.Parallel()
			if got := algorithmsOf(testCase.keyType); !slices.Equal(got, testCase.want) {
				t.Fatalf("algorithmsOf() = %v", got)
			}
		})
	}
}

func TestKeepAlive(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		silent bool
	}{{"answered", false}, {"unanswered", true}}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			_, hostKey := newKey(t)
			s := newServer(t, testCase.silent, hostKey)
			s.endpoint.AliveInterval, s.endpoint.AliveCount = 20*time.Millisecond, 3
			client, err := Dial(t.Context(), s.endpoint, s.options)
			if err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			go func() {
				_ = client.Wait()
				close(ended)
			}()
			wait := 500 * time.Millisecond
			if testCase.silent {
				wait = 10 * time.Second
			}
			select {
			case <-ended:
				if !testCase.silent {
					t.Error("gave up a host that answers")
				}
			case <-time.After(wait):
				if testCase.silent {
					t.Error("kept a host that does not answer")
				}
			}
			for range 2 {
				if err := client.Close(); err != nil {
					t.Errorf("Close() = %v", err)
				}
			}
		})
	}
}

// throughDialer is an HTTP client that keeps no connection, so that each request asks the Dialer for one.
func throughDialer(dialer *Dialer) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true}}
}

func get(ctx context.Context, client *http.Client, address string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", fmt.Errorf("new request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil || response == nil {
		return "", fmt.Errorf("do: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	return string(data), err //nolint:wrapcheck // The test's own.
}

func TestDialer(t *testing.T) {
	t.Parallel()
	far := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.TrimPrefix(r.URL.Path, "/")) //nolint:gosec // G705: read by the test alone.
	}))
	t.Cleanup(far.Close)
	_, hostKey := newKey(t)
	s := newServer(t, false, hostKey)
	dialer := NewDialer(s.endpoint, s.options)
	client := throughDialer(dialer)
	if s.count() != 0 {
		t.Fatal("connected before it was asked to")
	}

	var group sync.WaitGroup
	for index := range 8 {
		group.Go(func() {
			want := strconv.Itoa(index)
			if got, err := get(t.Context(), client, far.URL+"/"+want); err != nil || got != want {
				t.Errorf("get(%s) = %q, %v", want, got, err)
			}
		})
	}
	group.Wait()
	if s.count() != 1 {
		t.Fatalf("made %d ssh connections for requests at once", s.count())
	}

	_, err := get(t.Context(), client, "http://"+unusedAddress(t))
	if _, ok := errors.AsType[*ssh.OpenChannelError](err); !ok || s.count() != 1 {
		t.Fatalf("an address nothing listens on: %v, over ssh connection %d", err, s.count())
	}

	s.hangUp()
	if got, err := get(t.Context(), client, far.URL+"/again"); err != nil || got != "again" || s.count() != 2 {
		t.Fatalf("after the connection was lost: %q, %v, over ssh connection %d", got, err, s.count())
	}

	for range 2 {
		if err := dialer.Close(); err != nil {
			t.Fatalf("Close() = %v", err)
		}
	}
	if _, err := get(t.Context(), client, far.URL); !errors.Is(err, ErrDialerClosed) || s.count() != 2 {
		t.Fatalf("after Close: %v", err)
	}
}

// connecting returns a Dialer whose connecting never comes to anything, and a channel that is closed once it is under way.
func connecting(t *testing.T) (*Dialer, chan struct{}) {
	t.Helper()
	_, key := newKey(t)
	begun := make(chan struct{})
	return NewDialer(&Endpoint{Address: "192.0.2.1:22"}, &Options{
		KnownHosts: writeFile(t, "known_hosts", nil),
		Signers:    []ssh.Signer{key},
		DialContext: func(ctx context.Context, _ string, _ string) (net.Conn, error) {
			close(begun)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}), begun
}

func TestDialerWaitsNoLongerThanAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dialer, begun := connecting(t)
		go func() { _, _ = dialer.DialContext(t.Context(), "tcp", "127.0.0.1:1") }()
		<-begun
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		started := time.Now()
		if _, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:1"); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != time.Second {
			t.Fatalf("DialContext() = %v after %s", err, time.Since(started))
		}
		_ = dialer.Close()
	})
}

func TestDialerCloseEndsTheConnecting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dialer, begun := connecting(t)
		failed := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := dialer.DialContext(t.Context(), "tcp", "127.0.0.1:1")
				failed <- err
			}()
		}
		<-begun
		synctest.Wait()
		started := time.Now()
		if err := dialer.Close(); err != nil || time.Since(started) != 0 {
			t.Fatalf("Close() = %v after %s", err, time.Since(started))
		}
		for range 2 {
			if err := <-failed; !errors.Is(err, ErrDialerClosed) {
				t.Fatalf("DialContext() = %v", err)
			}
		}
	})
}

func TestDialerKeepsTheConnectionOverABadAddress(t *testing.T) { //nolint:tparallel // The cases share the connection.
	t.Parallel()
	far := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "there") }))
	t.Cleanup(far.Close)
	_, hostKey := newKey(t)
	s := newServer(t, false, hostKey)
	dialer := NewDialer(s.endpoint, s.options)
	t.Cleanup(func() { _ = dialer.Close() })
	client := throughDialer(dialer)
	testCases := []struct {
		name, network, address string
		// asked is that the host is, and refuses.
		asked bool
	}{
		{"no port", "tcp", "localhost", false},
		{"a port that is no number", "tcp", "localhost:http", false},
		{"a port out of range", "tcp", "127.0.0.1:99999", false},
		{"a network ssh does not forward", "udp", "127.0.0.1:53", false},
		{"a socket that is not forwarded", "unix", "/none", true},
	}
	for _, testCase := range testCases { //nolint:paralleltest // They share the connection, whose count is what is checked.
		t.Run(testCase.name, func(t *testing.T) {
			_, err := dialer.DialContext(t.Context(), testCase.network, testCase.address)
			if _, asked := errors.AsType[*ssh.OpenChannelError](err); err == nil || asked != testCase.asked {
				t.Fatalf("DialContext() = %v", err)
			}
			if got, err := get(t.Context(), client, far.URL); err != nil || got != "there" || s.count() != 1 {
				t.Fatalf("afterwards: %q, %v, over ssh connection %d", got, err, s.count())
			}
		})
	}
}

// TestDialerGivesUp has a host that hangs up on whoever asks for a connection, each time.
func TestDialerGivesUp(t *testing.T) {
	t.Parallel()
	_, hostKey := newKey(t)
	s := newServer(t, false, hostKey)
	s.hangsUp = true
	dialer := NewDialer(s.endpoint, s.options)
	t.Cleanup(func() { _ = dialer.Close() })
	if _, err := dialer.DialContext(t.Context(), "tcp", "127.0.0.1:1"); err == nil || s.count() != 1 {
		t.Fatalf("with a connection of its own: %v, over ssh connection %d", err, s.count())
	}
	if _, _, err := dialer.connected(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := dialer.DialContext(t.Context(), "tcp", "127.0.0.1:1"); err == nil || s.count() != 3 {
		t.Fatalf("with one there was: %v, over ssh connection %d", err, s.count())
	}
}

func TestDialerPassesOnAFailureToConnect(t *testing.T) {
	t.Parallel()
	_, hostKey := newKey(t)
	s := newServer(t, false, hostKey)
	s.endpoint.Address = unusedAddress(t)
	dialer := NewDialer(s.endpoint, s.options)
	for range 2 {
		if _, err := dialer.DialContext(t.Context(), "tcp", "127.0.0.1:1"); err == nil {
			t.Fatal("connected")
		}
	}
	if err := dialer.Close(); err != nil {
		t.Fatal(err)
	}
}
