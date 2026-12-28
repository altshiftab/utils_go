//go:build unix

package dbus

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// passed is a message a fake bus sends with as many descriptors, all of the write end of one pipe, and naming as many
// as named.
type passed struct {
	sent  *sent
	files int
	named uint32
}

// socketPair is a connected pair of Unix sockets.
func socketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()

	descriptors, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}
	var pair [2]*net.UnixConn
	for index, descriptor := range descriptors {
		file := os.NewFile(uintptr(descriptor), "pair")
		conn, err := net.FileConn(file)
		_ = file.Close()
		if err != nil {
			t.Fatalf("file conn: %v", err)
		}
		unixConn, ok := conn.(*net.UnixConn)
		if !ok {
			t.Fatalf("a %T, not a Unix connection", conn)
		}
		pair[index] = unixConn
		t.Cleanup(func() { _ = unixConn.Close() })
	}

	return pair[0], pair[1]
}

// openPassing opens a connection to a fake bus that agrees to pass descriptors, if agree says so, and answers the one
// call after Hello with messages. The reader is the pipe's read end, which ends once every descriptor passed is closed.
func openPassing(t *testing.T, agree string, messages func(request *Message) []*passed) (*Conn, *os.File, error) {
	t.Helper()

	client, server := socketPair(t)
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	t.Cleanup(func() { _ = readEnd.Close() })

	served := make(chan struct{})
	go func() {
		defer close(served)
		defer writeEnd.Close()
		reader := bufio.NewReader(server)
		_, _ = reader.ReadString('\n')
		_, _ = io.WriteString(server, "OK 0123456789abcdef\r\n")
		if line, _ := reader.ReadString('\n'); line != "NEGOTIATE_UNIX_FD\r\n" {
			t.Errorf("asked for descriptors with %q", line)
		}
		_, _ = io.WriteString(server, agree+"\r\n")
		if agree != "AGREE_UNIX_FD" {
			return
		}
		_, _ = reader.ReadString('\n')
		hello, err := ReadMessage(reader)
		if err != nil {
			t.Errorf("read hello: %v", err)
			return
		}
		data, _ := reply(hello, BusName, "s", ":1.42").message.Marshal("s")
		_, _ = server.Write(data)

		request, err := ReadMessage(reader)
		if err != nil {
			return
		}
		for _, current := range messages(request) {
			if current.named > 0 {
				current.sent.message.Fields[FieldUnixFds] = current.named
			}
			data, err := current.sent.message.Marshal(current.sent.signature)
			if err != nil {
				t.Errorf("marshal: %v", err)
				return
			}
			if current.sent.garbled {
				data[len(data)-3] = 'z'
			}
			var rights []byte
			if current.files > 0 {
				descriptors := make([]int, current.files)
				for index := range descriptors {
					descriptors[index] = int(writeEnd.Fd())
				}
				rights = syscall.UnixRights(descriptors...)
			}
			if _, _, err := server.WriteMsgUnix(data, rights, nil); err != nil {
				t.Errorf("write msg unix: %v", err)
			}
		}
	}()

	opened, err := OpenWithDescriptors(client)
	t.Cleanup(func() {
		_ = client.Close()
		<-served
	})

	return opened, readEnd, err
}

// ended reports whether every descriptor of the pipe's write end is closed.
func ended(t *testing.T, readEnd *os.File) bool {
	t.Helper()

	_ = readEnd.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, err := readEnd.Read(make([]byte, 1))
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read: %v", err)
	}

	return errors.Is(err, io.EOF)
}

func TestCallWithDescriptors(t *testing.T) {
	t.Parallel()

	const peer = ":1.7"
	answer := func(request *Message) *passed {
		return &passed{sent: reply(request, peer, "s", "real"), files: 1, named: 1}
	}

	testCases := []struct {
		name     string
		messages func(request *Message) []*passed
		// want is how many descriptors the reply comes with.
		want    int
		wantErr error
		// open is whether a descriptor is left open once the reply's are closed, for Close to.
		open bool
	}{
		{name: "one", messages: func(request *Message) []*passed { return []*passed{answer(request)} }, want: 1},
		{
			name: "several",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: reply(request, peer, "s", "real"), files: 3, named: 3}}
			},
			want: 3,
		},
		{
			name: "none",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: reply(request, peer, "s", "real")}}
			},
		},
		{
			name: "a signal's are closed, the reply's its own",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: signal(peer, "Told", "x"), files: 2, named: 2}, answer(request)}
			},
			want: 1,
		},
		{
			name: "another peer's reply's are closed",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: reply(request, ":1.66", "s", "forged"), files: 1, named: 1}, answer(request)}
			},
			want: 1,
		},
		{
			name: "those of a message that does not parse are closed",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: garble(signal(peer, "Told", "x")), files: 1, named: 1}, answer(request)}
			},
			want: 1,
		},
		{
			name: "an error's are closed",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: errorReply(request, peer, "x.No", "no"), files: 1, named: 1}}
			},
			wantErr: ErrRefused,
		},
		{
			name: "fewer than named",
			messages: func(request *Message) []*passed {
				return []*passed{{sent: reply(request, peer, "s", "real"), files: 1, named: 2}}
			},
			wantErr: ErrMessage,
			open:    true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			opened, readEnd, err := openPassing(t, "AGREE_UNIX_FD", testCase.messages)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			answered, err := opened.Call(peer, "/x", "x.Y", "Do", "")
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("call: %v, want %v", err, testCase.wantErr)
			}
			if testCase.wantErr == nil {
				if len(answered.Descriptors) != testCase.want {
					t.Fatalf("%d descriptors, want %d", len(answered.Descriptors), testCase.want)
				}
				if testCase.want > 0 && ended(t, readEnd) {
					t.Error("the reply's descriptors were closed")
				}
				for _, descriptor := range answered.Descriptors {
					flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, descriptor.Fd(), syscall.F_GETFD, 0)
					if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
						t.Errorf("descriptor flags %#x, %v; want closed on exec", flags, errno)
					}
					_ = descriptor.Close()
				}
			}
			if got := !ended(t, readEnd); got != testCase.open {
				t.Errorf("a descriptor left open: %t, want %t", got, testCase.open)
			}
			if err := opened.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			if !ended(t, readEnd) {
				t.Error("Close left a descriptor open")
			}
		})
	}
}

// Descriptors of the signals read by Wait are closed.
func TestWaitClosesDescriptors(t *testing.T) {
	t.Parallel()

	const peer = ":1.7"
	opened, readEnd, err := openPassing(t, "AGREE_UNIX_FD", func(request *Message) []*passed {
		return []*passed{
			{sent: reply(request, peer, "")},
			{sent: signal(peer, "Told", "x"), files: 1, named: 1},
		}
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := opened.Call(peer, "/x", "x.Y", "Do", ""); err != nil {
		t.Fatalf("call: %v", err)
	}
	told, err := opened.Wait(func(current *Message) bool { return current.Member() == "Told" })
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if len(told.Descriptors) != 0 || !ended(t, readEnd) {
		t.Errorf("a signal came with %d descriptors, or one was left open", len(told.Descriptors))
	}
}

func TestOpenWithDescriptorsRefused(t *testing.T) {
	t.Parallel()

	_, _, err := openPassing(t, "ERROR", nil)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "file descriptors") {
		t.Errorf("open: %v, want %v for file descriptors", err, ErrRefused)
	}
	if _, err := OpenWithDescriptors(nil); err == nil {
		t.Error("opened a nil connection")
	}
}
