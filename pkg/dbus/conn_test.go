package dbus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
)

// errFakeBus is a client the fake bus did not expect.
var errFakeBus = errors.New("the fake bus was not spoken to as a bus")

// sent is a message a fake bus sends, with the signature of its body.
type sent struct {
	message   *Message
	signature string
}

// serveBus is a bus at the far end of conn: it authenticates the client, answers Hello itself as the bus does, and
// writes whatever respond gives for every other request.
func serveBus(conn net.Conn, respond func(request *Message) []*sent) error {
	reader := bufio.NewReader(conn)
	if nul, err := reader.ReadByte(); err != nil || nul != 0 {
		return fmt.Errorf("%w: no NUL before authentication", errFakeBus)
	}
	if line, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "AUTH EXTERNAL ") {
		return fmt.Errorf("%w: not EXTERNAL authentication: %q", errFakeBus, line)
	}
	if _, err := io.WriteString(conn, "OK 0123456789abcdef\r\n"); err != nil {
		return err
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "BEGIN\r\n" {
		return fmt.Errorf("%w: no BEGIN", errFakeBus)
	}

	for {
		request, err := ReadMessage(reader)
		if err != nil {
			return nil
		}
		var messages []*sent
		if request.Member() == "Hello" {
			messages = []*sent{reply(request, BusName, "s", ":1.42")}
		} else {
			messages = respond(request)
		}
		for _, current := range messages {
			data, err := current.message.Marshal(current.signature)
			if err != nil {
				return err
			}
			if _, err := conn.Write(data); err != nil {
				return err
			}
		}
	}
}

// reply is a method return to request from sender.
func reply(request *Message, sender string, signature string, body ...any) *sent {
	return &sent{
		message: &Message{
			Type:   TypeMethodReturn,
			Serial: 1000 + request.Serial,
			Fields: map[byte]any{FieldReplySerial: request.Serial, FieldSender: sender},
			Body:   body,
		},
		signature: signature,
	}
}

// errorReply is an error reply to request from sender.
func errorReply(request *Message, sender string, name string, text string) *sent {
	return &sent{
		message: &Message{
			Type:   TypeError,
			Serial: 1000 + request.Serial,
			Fields: map[byte]any{FieldReplySerial: request.Serial, FieldSender: sender, FieldErrorName: name},
			Body:   []any{text},
		},
		signature: "s",
	}
}

// signal is a signal from sender.
func signal(sender string, member string, text string) *sent {
	return &sent{
		message: &Message{
			Type:   TypeSignal,
			Serial: 7,
			Fields: map[byte]any{FieldSender: sender, FieldPath: "/x", FieldInterface: "x.Y", FieldMember: member},
			Body:   []any{text},
		},
		signature: "s",
	}
}

// openFake opens a connection to a fake bus that responds as respond does.
func openFake(t *testing.T, respond func(request *Message) []*sent) *Conn {
	t.Helper()

	client, server := net.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- serveBus(server, respond)
		_ = server.Close()
	}()
	t.Cleanup(func() {
		_ = client.Close()
		if err := <-served; err != nil {
			t.Errorf("fake bus: %v", err)
		}
	})

	opened, err := Open(client)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	return opened
}

func TestOpen(t *testing.T) {
	t.Parallel()

	opened := openFake(t, func(*Message) []*sent { return nil })
	if got := opened.UniqueName(); got != ":1.42" {
		t.Errorf("unique name %q, want :1.42", got)
	}
}

func TestOpenRefusesNil(t *testing.T) {
	t.Parallel()

	if _, err := Open(nil); err == nil {
		t.Error("opened a nil connection")
	}
}

func TestCall(t *testing.T) {
	t.Parallel()

	const peer = ":1.7"

	testCases := []struct {
		name        string
		destination string
		respond     func(request *Message) []*sent
		want        string
		wantError   string
	}{
		{
			name:        "a reply from the peer called",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{reply(request, peer, "s", "real")}
			},
			want: "real",
		},
		{
			name:        "a reply of the right serial from another peer is not the answer",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{reply(request, ":1.66", "s", "forged"), reply(request, peer, "s", "real")}
			},
			want: "real",
		},
		{
			name:        "an error from another peer is not the answer either",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{errorReply(request, ":1.66", "x.Forged", "no"), reply(request, peer, "s", "real")}
			},
			want: "real",
		},
		{
			name:        "the bus answers a call it could not deliver",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{errorReply(request, BusName, "org.freedesktop.DBus.Error.ServiceUnknown", "gone")}
			},
			wantError: "org.freedesktop.DBus.Error.ServiceUnknown",
		},
		{
			name:        "the bus is answered by the bus alone",
			destination: BusName,
			respond: func(request *Message) []*sent {
				return []*sent{reply(request, peer, "s", "forged"), reply(request, BusName, "s", "real")}
			},
			want: "real",
		},
		{
			name:        "a reply of another serial is not the answer",
			destination: peer,
			respond: func(request *Message) []*sent {
				other := &Message{Serial: request.Serial + 1}
				return []*sent{reply(other, peer, "s", "stale"), reply(request, peer, "s", "real")}
			},
			want: "real",
		},
		{
			name:        "a well-known name is answered by whoever answers",
			destination: "x.Peer",
			respond: func(request *Message) []*sent {
				return []*sent{reply(request, ":1.9", "s", "owner")}
			},
			want: "owner",
		},
		{
			name:        "an error reply is an Error",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{errorReply(request, peer, "x.Error.Busy", "in use")}
			},
			wantError: "x.Error.Busy",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			opened := openFake(t, testCase.respond)
			answer, err := opened.Call(testCase.destination, "/x", "x.Y", "Get", "")
			if testCase.wantError != "" {
				replyError, ok := errors.AsType[*Error](err)
				if !ok || replyError.Name != testCase.wantError || !errors.Is(err, ErrRefused) {
					t.Fatalf("error %v, want an %s Error", err, testCase.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			if got, _ := answer.Body[0].(string); got != testCase.want {
				t.Errorf("answer %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestWait(t *testing.T) {
	t.Parallel()

	const peer = ":1.7"

	opened := openFake(t, func(request *Message) []*sent {
		switch request.Member() {
		case "AddMatch":
			// signals read while waiting for a reply are kept for Wait
			return []*sent{signal(peer, "Early", "first"), reply(request, BusName, "")}
		case "Go":
			return []*sent{reply(request, peer, ""), signal(":1.66", "Late", "forged"), signal(peer, "Late", "real")}
		default:
			return []*sent{errorReply(request, BusName, "org.freedesktop.DBus.Error.UnknownMethod", request.Member())}
		}
	})

	if err := opened.AddMatch("type='signal'"); err != nil {
		t.Fatalf("add match: %v", err)
	}
	if _, err := opened.Call(peer, "/x", "x.Y", "Go", ""); err != nil {
		t.Fatalf("call: %v", err)
	}

	testCases := []struct {
		name   string
		member string
		want   string
	}{
		{name: "a signal read during a call", member: "Early", want: "first"},
		{name: "the first signal match takes, skipping another sender's", member: "Late", want: "real"},
	}

	for _, testCase := range testCases {
		read, err := opened.Wait(func(message *Message) bool {
			return message.Member() == testCase.member && message.Sender() == peer
		})
		if err != nil {
			t.Fatalf("%s: wait: %v", testCase.name, err)
		}
		if got, _ := read.Body[0].(string); got != testCase.want {
			t.Errorf("%s: %q, want %q", testCase.name, got, testCase.want)
		}
	}
}

func TestBound(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()

		ctx, cancel := context.WithCancel(t.Context())
		stop := Bound(ctx, client)
		defer stop()

		read := make(chan error, 1)
		go func() {
			_, err := ReadMessage(client)
			read <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-read; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("a read on a cancelled bound returned %v, want %v", err, os.ErrDeadlineExceeded)
		}
	})
}

func TestSystemBusSocket(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		address string
		want    string
		wantErr bool
	}{
		{name: "the default without an address", want: DefaultSystemBusSocket},
		{name: "a path", address: "unix:path=/var/run/dbus/system_bus_socket", want: "/var/run/dbus/system_bus_socket"},
		{name: "no Unix socket", address: "tcp:host=localhost,port=1", wantErr: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := SystemBusSocket(testCase.address)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("got %q", got)
				}
				return
			}
			if err != nil || got != testCase.want {
				t.Errorf("got %q, %v; want %q", got, err, testCase.want)
			}
		})
	}
}

func TestErrorText(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name  string
		error *Error
		want  string
	}{
		{name: "a name and a text", error: &Error{Name: "x.Error.Busy", Text: "in use"}, want: "x.Error.Busy: in use"},
		{name: "a name alone", error: &Error{Name: "x.Error.Busy"}, want: "x.Error.Busy"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := testCase.error.Error(); got != testCase.want {
				t.Errorf("%q, want %q", got, testCase.want)
			}
		})
	}
}

func TestMessageAccessorsOfNil(t *testing.T) {
	t.Parallel()

	var message *Message
	if message.Sender() != "" || message.Member() != "" {
		t.Error("a nil message has fields")
	}
	if _, err := message.Marshal(""); err == nil {
		t.Error("a nil message marshalled")
	}
}
