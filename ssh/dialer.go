package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"golang.org/x/crypto/ssh"
)

// ErrDialerClosed is a connection asked of a Dialer after its Close.
var ErrDialerClosed = errors.New("the ssh dialer is closed")

// Dialer makes connections from a host at the far end of an SSH connection, as ssh -L does without a port on this side.
// Its DialContext suits an http.Transport.
//
// The SSH connection is made when it is first needed, serves every connection after that, and is made again once lost.
// One to a host that is gone without a word is known to be lost by the Endpoint's AliveInterval, and without that only
// when TCP gives up, many minutes later.
type Dialer struct {
	endpoint *Endpoint
	options  *Options
	// closing ends once the Dialer is closed, and with it the connecting that is under way.
	closing context.Context //nolint:containedctx // It is the Dialer's own life, which no call's context covers.
	end     context.CancelFunc
	// held has the SSH connection, nil if there is none, while nobody is using it, so that waiting for it can be given up.
	held chan *Client
}

// NewDialer returns a Dialer, which must be closed. It connects to nothing yet.
func NewDialer(endpoint *Endpoint, options *Options) *Dialer {
	closing, end := context.WithCancel(context.Background())
	dialer := &Dialer{endpoint: endpoint, options: options, closing: closing, end: end, held: make(chan *Client, 1)}
	dialer.held <- nil
	return dialer
}

// DialContext connects to an address as the host at the far end sees it: a host and a numeric port, or for the network
// unix a path.
func (d *Dialer) DialContext(ctx context.Context, network string, address string) (net.Conn, error) {
	if err := checkAddress(network, address); err != nil {
		return nil, err
	}
	for again := true; ; again = false {
		client, made, err := d.connected(ctx)
		if err != nil {
			return nil, err
		}
		connection, err := client.DialContext(ctx, network, address)
		if err == nil {
			return connection, nil
		}
		err = altshiftErrors.NewWithTrace(fmt.Errorf("ssh client dial context: %w", err), network, address)
		// The host answering that it cannot connect is a sound SSH connection, and so may one be that took too long.
		if _, refused := errors.AsType[*ssh.OpenChannelError](err); refused || ctx.Err() != nil {
			return nil, err
		}
		// Anything else is the SSH connection lost. Closed, it is replaced by whoever needs it next.
		_ = client.Close()
		if made || !again {
			return nil, err
		}
	}
}

// checkAddress refuses what would fail before the host is asked, which must not be taken for a lost SSH connection.
func checkAddress(network string, address string) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return altshiftErrors.NewWithTrace(fmt.Errorf("net split host port: %w", err), address)
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return altshiftErrors.NewWithTrace(fmt.Errorf("strconv parse uint: %w", err), address)
		}
		return nil
	case "unix":
		return nil
	default:
		return altshiftErrors.NewWithTrace(net.UnknownNetworkError(network))
	}
}

// connected returns the SSH connection, and whether it had to be made.
func (d *Dialer) connected(ctx context.Context) (*Client, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(d.closing, cancel)() //nolint:contextcheck // It is Close's end of the connecting.

	var client *Client
	select {
	case client = <-d.held:
	case <-ctx.Done():
		return nil, false, altshiftErrors.NewWithTrace(errors.Join(d.closedError(), fmt.Errorf("wait for the ssh connection: %w", ctx.Err())))
	}
	defer func() { d.held <- client }()
	if err := d.closedError(); err != nil {
		return nil, false, altshiftErrors.NewWithTrace(err)
	}
	if client != nil && !client.isClosed() {
		return client, false, nil
	}
	made, err := Dial(ctx, d.endpoint, d.options)
	if err != nil {
		client = nil
		return nil, false, errors.Join(d.closedError(), err)
	}
	client = made
	return client, true, nil
}

func (d *Dialer) closedError() error {
	if d.closing.Err() != nil {
		return ErrDialerClosed
	}
	return nil
}

// Close ends the SSH connection, and with it those made through it.
func (d *Dialer) Close() error {
	d.end()
	client := <-d.held
	d.held <- nil
	if client == nil {
		return nil
	}
	return client.Close()
}
