// Package ssh connects to hosts over SSH within the process: to the host an alias in ~/.ssh/config names, whose key
// known_hosts holds, with a key the ssh agent signs with. No ssh program is started, and no private key is used: one that a
// TPM holds stays there.
//
// It is a module of its own, so that golang.org/x/crypto comes with it to those who import it alone.
package ssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

const (
	connectTimeout = 15 * time.Second
	// handshakeTimeout includes the agent's signing.
	handshakeTimeout = 30 * time.Second
	keepAliveRequest = "keepalive@openssh.com"
)

var (
	// ErrNoAgent is there being no ssh agent to sign with.
	ErrNoAgent = errors.New("no ssh agent: SSH_AUTH_SOCK is not set")
	// ErrAgent is an agent that failed, as opposed to the host.
	ErrAgent = errors.New("the ssh agent failed")
	// ErrNoIdentity is an agent that holds none of the keys the config allows.
	ErrNoIdentity = errors.New("the ssh agent holds none of the identities to use")
)

// defaultIdentityFiles are those ssh tries where the config names none.
var defaultIdentityFiles = []string{"~/.ssh/id_rsa", "~/.ssh/id_ecdsa", "~/.ssh/id_ecdsa_sk", "~/.ssh/id_ed25519", "~/.ssh/id_ed25519_sk"}

// Options are how a host is reached, beyond what its Endpoint says. A nil one has the defaults throughout.
type Options struct {
	// KnownHosts is the file the host's key is checked against, ~/.ssh/known_hosts by default. A host that is not in it is
	// refused, whatever the config says of StrictHostKeyChecking.
	KnownHosts string
	// AgentSocket is that of the ssh agent, $SSH_AUTH_SOCK by default.
	AgentSocket string
	// Signers sign instead of the agent.
	Signers []ssh.Signer
	// DialContext makes the connection to the host, instead of a net.Dialer.
	DialContext func(ctx context.Context, network string, address string) (net.Conn, error)
}

// Client is a connection to a host. Its DialContext makes connections from there.
type Client struct {
	*ssh.Client

	// closed ends the keepalive, which background runs.
	closed     chan struct{}
	closeOnce  sync.Once
	background sync.WaitGroup
}

// Dial connects to a host. The context bounds the connecting and not the connection, which lasts until it is closed.
func Dial(ctx context.Context, endpoint *Endpoint, options *Options) (*Client, error) {
	if endpoint == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("endpoint"))
	}
	if options == nil {
		options = &Options{}
	}

	knownHosts := options.KnownHosts
	if knownHosts == "" {
		var err error
		if knownHosts, err = inSshDirectory("known_hosts"); err != nil {
			return nil, err
		}
	}
	hostKeys, err := knownhosts.New(knownHosts)
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("knownhosts new: %w", err), knownHosts)
	}

	signers := options.Signers
	if signers == nil {
		connection, err := dialAgent(ctx, options.AgentSocket)
		if err != nil {
			return nil, err
		}
		// The agent signs in the handshake alone.
		defer func() { _ = connection.Close() }()
		defer context.AfterFunc(ctx, func() { _ = connection.Close() })()
		if signers, err = agentSigners(connection, endpoint); err != nil {
			return nil, errors.Join(ctx.Err(), err)
		}
	}

	config := &ssh.ClientConfig{User: endpoint.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signers...)}, HostKeyCallback: hostKeys}
	connected, err := handshake(ctx, endpoint.Address, options, config)
	// The file may hold another of the host's keys than the one it offered first: it is asked for those the file holds, as
	// ssh asks.
	if keyError, ok := errors.AsType[*knownhosts.KeyError](err); ok && len(keyError.Want) > 0 {
		unknown := err
		for _, known := range keyError.Want {
			config.HostKeyAlgorithms = append(config.HostKeyAlgorithms, algorithmsOf(known.Key.Type())...)
		}
		connected, err = handshake(ctx, endpoint.Address, options, config)
		// It has none of them: that its key is another is the error.
		if _, none := errors.AsType[*ssh.AlgorithmNegotiationError](err); none {
			err = unknown
		}
	}
	if err != nil {
		return nil, err
	}

	client := &Client{Client: connected, closed: make(chan struct{})}
	if endpoint.AliveInterval > 0 {
		client.background.Go(func() { client.keepAlive(endpoint.AliveInterval, max(endpoint.AliveCount, 1)) })
	}
	return client, nil
}

// isClosed reports whether Close has been called.
func (c *Client) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// Close ends the connection, and with it those made through it.
func (c *Client) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	err := c.Client.Close()
	c.background.Wait()
	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		return altshiftErrors.NewWithTrace(fmt.Errorf("ssh client close: %w", err))
	}
	return nil
}

// keepAlive asks the host every interval whether it is there, one question at a time, and closes the connection once one
// has gone unanswered for count intervals. A host gone from the network would otherwise hold whatever waits for it until
// TCP gives up, many minutes later.
func (c *Client) keepAlive(interval time.Duration, count int) {
	answers := make(chan error, 1)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	asking, unanswered := false, 0
	for {
		select {
		case <-c.closed:
			return
		case err := <-answers:
			asking, unanswered = false, 0
			if err != nil {
				_ = c.Client.Close()
				return
			}
		case <-ticker.C:
			if asking {
				if unanswered++; unanswered >= count {
					_ = c.Client.Close()
					return
				}
				continue
			}
			asking = true
			// It ends with the connection, if not before.
			c.background.Go(func() {
				_, _, err := c.SendRequest(keepAliveRequest, true, nil)
				answers <- err
			})
		}
	}
}

// handshake connects to the host and authenticates.
func handshake(ctx context.Context, address string, options *Options, config *ssh.ClientConfig) (*ssh.Client, error) {
	dial := options.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	dialCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	connection, err := dial(dialCtx, "tcp", address)
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("dial: %w", err), address)
	}
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stop()
	if err := connection.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		_ = connection.Close()
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("connection set deadline: %w", err), address)
	}
	established, channels, requests, err := ssh.NewClientConn(connection, address, config)
	if err != nil {
		_ = connection.Close()
		return nil, altshiftErrors.NewWithTrace(errors.Join(ctx.Err(), fmt.Errorf("ssh new client conn: %w", err)), address)
	}
	if err := connection.SetDeadline(time.Time{}); err != nil {
		_ = established.Close()
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("connection set deadline: %w", err), address)
	}
	if !stop() {
		// The context ended as the handshake did, and the connection is being closed.
		_ = established.Close()
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("ssh new client conn: %w", ctx.Err()), address)
	}
	return ssh.NewClient(established, channels, requests), nil
}

// algorithmsOf are the algorithms a host proves a key of a type with. SHA-1 is not among those of an RSA key.
func algorithmsOf(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{keyType}
}

func dialAgent(ctx context.Context, socket string) (net.Conn, error) {
	if socket == "" {
		socket = os.Getenv("SSH_AUTH_SOCK")
	}
	if socket == "" {
		return nil, altshiftErrors.NewWithTrace(ErrNoAgent)
	}
	connection, err := (&net.Dialer{Timeout: connectTimeout}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: net dial: %w", ErrAgent, err), socket)
	}
	// One that hangs fails, rather than whatever waits for it. It may be needed for a second handshake.
	if err := connection.SetDeadline(time.Now().Add(2 * (connectTimeout + handshakeTimeout))); err != nil {
		_ = connection.Close()
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("connection set deadline: %w", err), socket)
	}
	return connection, nil
}

// agentSigners are the agent's keys, of those the endpoint allows: first those it names, in its order, as a host admits
// only a few tries.
func agentSigners(connection net.Conn, endpoint *Endpoint) ([]ssh.Signer, error) {
	held, err := agent.NewClient(connection).Signers()
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("%w: agent signers: %w", ErrAgent, err))
	}
	files := endpoint.IdentityFiles
	if len(files) == 0 {
		files = defaultIdentityFiles
	}
	named := publicKeys(files)
	var signers, others []ssh.Signer
	for _, key := range named {
		for _, signer := range held {
			if string(signer.PublicKey().Marshal()) == key {
				signers = append(signers, &agentSigner{Signer: signer})
			}
		}
	}
	for _, signer := range held {
		if !slices.Contains(named, string(signer.PublicKey().Marshal())) {
			others = append(others, &agentSigner{Signer: signer})
		}
	}
	if !endpoint.IdentitiesOnly {
		signers = append(signers, others...)
	}
	if len(signers) == 0 {
		return nil, altshiftErrors.NewWithTrace(ErrNoIdentity, files)
	}
	return signers, nil
}

// publicKeys are the keys that files name, marshalled, each once. A file is a private key with its public half beside it,
// or a public one itself, and one that is neither names none, as to ssh.
func publicKeys(files []string) []string {
	var keys []string
	for _, file := range files {
		if rest, ok := strings.CutPrefix(file, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				continue
			}
			file = home + "/" + rest
		}
		// The public half first, so that a private key that has one is not opened.
		for _, path := range []string{file + ".pub", file} {
			data, err := os.ReadFile(path) //nolint:gosec // The files the user's config names.
			if err != nil {
				continue
			}
			key, _, _, _, err := ssh.ParseAuthorizedKey(data)
			if err != nil {
				continue
			}
			if marshalled := string(key.Marshal()); !slices.Contains(keys, marshalled) {
				keys = append(keys, marshalled)
			}
			break
		}
	}
	return keys
}

// agentSigner marks what fails in the agent as the agent's failure, since the handshake returns it as its own.
type agentSigner struct {
	ssh.Signer
}

func (s *agentSigner) Sign(random io.Reader, data []byte) (*ssh.Signature, error) {
	signature, err := s.Signer.Sign(random, data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAgent, err)
	}
	return signature, nil
}

func (s *agentSigner) SignWithAlgorithm(random io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	signer, ok := s.Signer.(ssh.AlgorithmSigner)
	if !ok {
		return s.Sign(random, data)
	}
	signature, err := signer.SignWithAlgorithm(random, data, algorithm)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAgent, err)
	}
	return signature, nil
}
