//go:build unix

package dbus

import (
	"fmt"
	"net"
	"os"
	"syscall"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
)

// maxDescriptors is how many descriptors one read takes: the most Linux passes at once (SCM_MAX_FD).
const maxDescriptors = 253

// OpenWithDescriptors is Open on a connection that is sent file descriptors too, as logind's Inhibit replies with:
// they come in the reply's Descriptors, closed on exec. Those of any other message are closed as it is read.
func OpenWithDescriptors(conn *net.UnixConn) (*Conn, error) {
	if conn == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("conn"))
	}
	queue := &descriptorQueue{}
	opened, err := open(conn, &descriptorReader{conn: conn, queue: queue, control: make([]byte, syscall.CmsgSpace(maxDescriptors*4))}, queue)
	if err != nil {
		queue.close()
		return nil, err
	}

	return opened, nil
}

// descriptorReader reads a connection, queueing the descriptors that come with what it reads.
type descriptorReader struct {
	conn    *net.UnixConn
	queue   *descriptorQueue
	control []byte
}

func (reader *descriptorReader) Read(data []byte) (int, error) {
	// ReadMsgUnix has the descriptors closed on exec
	length, controlLength, flags, _, err := reader.conn.ReadMsgUnix(data, reader.control)
	if controlLength > 0 {
		if queueErr := reader.enqueue(reader.control[:controlLength]); queueErr != nil {
			return length, queueErr
		}
	}
	if err != nil {
		return length, err //nolint:wrapcheck // an io.Reader's error, io.EOF among them, is its caller's to tell
	}
	if flags&syscall.MSG_CTRUNC != 0 {
		return length, altshiftErrors.NewWithTrace(fmt.Errorf("%w: file descriptors were lost", ErrMessage))
	}

	return length, nil
}

func (reader *descriptorReader) enqueue(control []byte) error {
	messages, err := syscall.ParseSocketControlMessage(control)
	if err != nil {
		return altshiftErrors.NewWithTrace(fmt.Errorf("syscall parse socket control message: %w", err))
	}
	for index := range messages {
		if messages[index].Header.Level != syscall.SOL_SOCKET || messages[index].Header.Type != syscall.SCM_RIGHTS {
			continue
		}
		descriptors, err := syscall.ParseUnixRights(&messages[index])
		if err != nil {
			return altshiftErrors.NewWithTrace(fmt.Errorf("syscall parse unix rights: %w", err))
		}
		for _, descriptor := range descriptors {
			reader.queue.files = append(reader.queue.files, os.NewFile(uintptr(descriptor), "dbus")) //nolint:gosec // a descriptor is not negative
		}
	}

	return nil
}
