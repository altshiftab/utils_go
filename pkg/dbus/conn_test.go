package dbus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// errFakeBus is a client the fake bus did not expect.
var errFakeBus = errors.New("the fake bus was not spoken to as a bus")

// sent is a message a fake bus sends, with the signature of its body. A garbled one is sent with a body that does not
// parse, as the bus passes on what a peer sent without checking the body.
type sent struct {
	message   *Message
	signature string
	garbled   bool
}

// garble is current with a body that does not parse: a variant of type z, which is none.
func garble(current *sent) *sent {
	current.message.Body = []any{&Variant{Signature: "y", Value: byte(0)}}
	current.signature = "v"
	current.garbled = true

	return current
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
			if current.garbled {
				// the body is the variant's signature (its length, y and a NUL) and its byte
				data[len(data)-3] = 'z'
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
		wantErr     error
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
			name:        "a message that does not parse is passed over",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{garble(signal(peer, "Garbled", "")), garble(reply(&Message{Serial: request.Serial + 1}, peer, "")), reply(request, peer, "s", "real")}
			},
			want: "real",
		},
		{
			name:        "a reply that does not parse fails the call",
			destination: peer,
			respond: func(request *Message) []*sent {
				return []*sent{garble(reply(request, peer, ""))}
			},
			wantErr: ErrMessage,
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
			if testCase.wantErr != nil {
				if !errors.Is(err, testCase.wantErr) {
					t.Fatalf("error %v, want %v", err, testCase.wantErr)
				}
				return
			}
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

func TestCallLeavesOutEmptyFields(t *testing.T) {
	t.Parallel()

	opened := openFake(t, func(request *Message) []*sent {
		_, hasInterface := request.Fields[FieldInterface]
		_, hasDestination := request.Fields[FieldDestination]
		return []*sent{reply(request, BusName, "bb", hasInterface, hasDestination)}
	})
	answer, err := opened.Call("", "/x", "", "Get", "")
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !reflect.DeepEqual(answer.Body, []any{false, false}) {
		t.Errorf("an interface and a destination sent: %v", answer.Body)
	}
}

func TestWaitDropsSignalsBeforeTheOneTaken(t *testing.T) {
	t.Parallel()

	opened := openFake(t, func(request *Message) []*sent {
		return []*sent{signal(":1.7", "A", "a"), signal(":1.7", "B", "b"), signal(":1.7", "C", "c"), reply(request, BusName, "")}
	})
	if err := opened.AddMatch("type='signal'"); err != nil {
		t.Fatalf("add match: %v", err)
	}

	for _, wanted := range []struct{ members, want string }{{members: "B", want: "b"}, {members: "AC", want: "c"}} {
		read, err := opened.Wait(func(message *Message) bool { return strings.Contains(wanted.members, message.Member()) })
		if err != nil {
			t.Fatalf("wait for %s: %v", wanted.members, err)
		}
		if got, _ := read.Body[0].(string); got != wanted.want {
			t.Errorf("waiting for %s took %q, want %q", wanted.members, got, wanted.want)
		}
	}
}

func TestLimitMessages(t *testing.T) {
	t.Parallel()

	const peer = ":1.7"
	long := strings.Repeat("x", 1000)
	opened := openFake(t, func(request *Message) []*sent {
		switch request.Member() {
		case "Long":
			return []*sent{reply(request, peer, "s", long)}
		default:
			longHeader := signal(peer, "LongHeader", "")
			longHeader.message.Fields[FieldPath] = "/" + long
			return []*sent{signal(peer, "Long", long), longHeader, signal(peer, "Short", "short"), reply(request, peer, "s", "real")}
		}
	})
	opened.LimitMessages(512)

	if _, err := opened.Call(peer, "/x", "x.Y", "Long", ""); !errors.Is(err, ErrMessage) {
		t.Errorf("a reply past the limit returned %v, want %v", err, ErrMessage)
	}
	answer, err := opened.Call(peer, "/x", "x.Y", "Get", "")
	if err != nil {
		t.Fatalf("call after a reply past the limit: %v", err)
	}
	if got, _ := answer.Body[0].(string); got != "real" {
		t.Errorf("answer %q, want real", got)
	}
	// the signals past the limit, in body or header, were read past and dropped
	read, err := opened.Wait(func(*Message) bool { return true })
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if read.Member() != "Short" {
		t.Errorf("waited for any signal and took %s, want Short", read.Member())
	}
}

func TestCallKeepsTheLatestSignals(t *testing.T) {
	t.Parallel()

	opened := openFake(t, func(request *Message) []*sent {
		var messages []*sent
		for index := range maxKept + 2 {
			messages = append(messages, signal(":1.7", "S", strconv.Itoa(index)))
		}
		return append(messages, reply(request, BusName, ""))
	})
	if err := opened.AddMatch("type='signal'"); err != nil {
		t.Fatalf("add match: %v", err)
	}
	if len(opened.signals) != maxKept {
		t.Errorf("%d signals kept, want %d", len(opened.signals), maxKept)
	}
	read, err := opened.Wait(func(*Message) bool { return true })
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if got, _ := read.Body[0].(string); got != "2" {
		t.Errorf("the earliest signal kept is %q, want 2", got)
	}
}

func TestWait(t *testing.T) {
	t.Parallel()

	const peer = ":1.7"

	opened := openFake(t, func(request *Message) []*sent {
		switch request.Member() {
		case "AddMatch":
			// signals read while waiting for a reply are kept for Wait
			return []*sent{garble(signal(peer, "Early", "")), signal(peer, "Early", "first"), reply(request, BusName, "")}
		case "Go":
			return []*sent{reply(request, peer, ""), signal(":1.66", "Late", "forged"), garble(signal(peer, "Late", "")), signal(peer, "Late", "real")}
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
		{name: "a signal read during a call, past one that does not parse", member: "Early", want: "first"},
		{name: "the first signal match takes, skipping another sender's and one that does not parse", member: "Late", want: "real"},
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
		if stop() {
			t.Error("undid a bound whose context is done")
		}
	})
}

// deadlineConn records the deadlines set on it.
type deadlineConn struct {
	net.Conn
	mutex     sync.Mutex
	deadlines []time.Time
}

func (conn *deadlineConn) SetDeadline(deadline time.Time) error {
	conn.mutex.Lock()
	defer conn.mutex.Unlock()
	conn.deadlines = append(conn.deadlines, deadline)

	return nil
}

func TestBoundOfAContextDone(t *testing.T) {
	t.Parallel()

	conn := &deadlineConn{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := time.Now()
	stop := Bound(ctx, conn)

	// by the time Bound returns, not whenever AfterFunc's goroutine runs
	conn.mutex.Lock()
	deadlines := slices.Clone(conn.deadlines)
	conn.mutex.Unlock()
	if len(deadlines) == 0 || deadlines[0].IsZero() || deadlines[0].Before(before) {
		t.Errorf("deadlines %v right after binding a context that is done, want one passed", deadlines)
	}
	if stop() {
		t.Error("undid a bound whose context is done")
	}
}

func TestBoundUndone(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if !Bound(ctx, client)() {
			t.Fatal("did not undo a bound whose context is not done")
		}

		read := make(chan error, 1)
		go func() {
			_, err := ReadMessage(client)
			read <- err
		}()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		select {
		case err := <-read:
			t.Fatalf("a read past the undone bound's deadline returned %v", err)
		default:
		}

		data, err := (&Message{Type: TypeSignal, Serial: 1, Fields: map[byte]any{FieldMember: "X"}}).Marshal("")
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if _, err := server.Write(data); err != nil {
			t.Fatalf("write: %v", err)
		}
		if err := <-read; err != nil {
			t.Errorf("read: %v", err)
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
