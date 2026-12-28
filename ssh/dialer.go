package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"golang.org/x/crypto/ssh"
)

// ErrDialerClosed is a connection asked of a Dialer after its Close.
var ErrDialerClosed = errors.New("the ssh dialer is closed")

// Dialer makes connections from a host at the far end of an SSH connection, as ssh -L does without a port on this side.
// Its DialContext suits an http.Transport.
//
// The SSH connection is made when it is first needed, serves every connection after that, and is made again once lost.
type Dialer struct {
	endpoint *Endpoint
	options  *Options
	// held has the state while nobody is using it, so that waiting for it can be given up.
	held chan *dialerState
}

type dialerState struct {
	client *Client
	closed bool
}

// NewDialer returns a Dialer, which must be closed. It connects to nothing yet.
func NewDialer(endpoint *Endpoint, options *Options) *Dialer {
	dialer := &Dialer{endpoint: endpoint, options: options, held: make(chan *dialerState, 1)}
	dialer.held <- &dialerState{}
	return dialer
}

// DialContext connects to an address as the host at the far end sees it.
func (d *Dialer) DialContext(ctx context.Context, network string, address string) (net.Conn, error) {
	for {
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
		d.drop(client)
		if made {
			return nil, err
		}
	}
}

// connected returns the SSH connection, and whether it had to be made.
func (d *Dialer) connected(ctx context.Context) (*Client, bool, error) {
	var state *dialerState
	select {
	case state = <-d.held:
	case <-ctx.Done():
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("wait for the ssh connection: %w", ctx.Err()))
	}
	defer func() { d.held <- state }()
	if state.closed {
		return nil, false, altshiftErrors.NewWithTrace(ErrDialerClosed)
	}
	if state.client != nil {
		return state.client, false, nil
	}
	client, err := Dial(ctx, d.endpoint, d.options)
	if err != nil {
		return nil, false, err
	}
	state.client = client
	return client, true, nil
}

// drop closes an SSH connection found to be lost, and forgets it unless it has been replaced already.
func (d *Dialer) drop(client *Client) {
	state := <-d.held
	if state.client == client {
		state.client = nil
	}
	d.held <- state
	_ = client.Close()
}

// Close ends the SSH connection, and with it those made through it.
func (d *Dialer) Close() error {
	state := <-d.held
	defer func() { d.held <- state }()
	state.closed = true
	client := state.client
	state.client = nil
	if client == nil {
		return nil
	}
	return client.Close()
}
