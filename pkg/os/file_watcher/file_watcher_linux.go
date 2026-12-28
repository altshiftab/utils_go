// Package file_watcher tells when a file changes, through Linux's inotify.
package file_watcher

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
)

var (
	// ErrLost is the file's directory having been removed, moved or unmounted, after which nothing more is told of.
	ErrLost = errors.New("the watched directory is gone")
	// errEvents is what the kernel is not to send: events cut short.
	errEvents = errors.New("malformed inotify events")
)

const (
	// fileEvents are those that leave a file's content, or whether it is there, changed. A write counts once the
	// writer closes the file (IN_CLOSE_WRITE), so that it is not read half written; IN_CREATE counts for a symbolic
	// link alone, as a file made is empty until it is written and closed.
	fileEvents = syscall.IN_CLOSE_WRITE | syscall.IN_MOVED_TO | syscall.IN_MOVED_FROM | syscall.IN_DELETE | syscall.IN_CREATE
	// lostEvents are those after which the directory at the path is not the one watched. IN_IGNORED and IN_UNMOUNT
	// come without being asked for.
	lostEvents = syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF | syscall.IN_IGNORED | syscall.IN_UNMOUNT

	// bufferSize holds many events; one is at most 16 bytes and a name of 256.
	bufferSize = 16 << 10
)

// Watcher watches one file.
type Watcher struct {
	path string
	name string
	file *os.File
}

// New watches the file at path from now on: a change made before Run is called is told of once it is. The directory
// is what is watched, so the file may be replaced by a rename, as an atomic write does, or not be there yet. Of a
// symbolic link the link is watched, not the file it leads to.
func New(path string) (*Watcher, error) {
	if path == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("path"))
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("filepath abs: %w", err), path)
	}

	descriptor, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("syscall inotify init1: %w", err))
	}
	directory := filepath.Dir(absolutePath)
	if _, err := syscall.InotifyAddWatch(descriptor, directory, fileEvents|syscall.IN_DELETE_SELF|syscall.IN_MOVE_SELF|syscall.IN_ONLYDIR); err != nil {
		_ = syscall.Close(descriptor)
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("syscall inotify add watch: %w", err), directory)
	}

	return &Watcher{
		path: absolutePath,
		name: filepath.Base(absolutePath),
		// not blocking, it is read through the runtime's poller, which a deadline interrupts
		file: os.NewFile(uintptr(descriptor), "inotify"), //nolint:gosec // a descriptor is not negative
	}, nil
}

// Close stops watching. Run does so itself as it returns.
func (watcher *Watcher) Close() error {
	if err := watcher.file.Close(); err != nil {
		return altshiftErrors.NewWithTrace(fmt.Errorf("file close: %w", err), watcher.path)
	}

	return nil
}

// Run calls changed after the file was written and closed, replaced, moved or removed, one call for changes that come
// together, until ctx is done, when it returns nil. It returns ErrLost once the file's directory is gone. A change made
// while changed runs is told of after it.
func (watcher *Watcher) Run(ctx context.Context, changed func()) error {
	defer watcher.file.Close()
	if changed == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("changed"))
	}

	stop := context.AfterFunc(ctx, func() { _ = watcher.file.SetReadDeadline(time.Now()) })
	defer stop()

	buffer := make([]byte, bufferSize)
	for {
		length, err := watcher.file.Read(buffer)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return altshiftErrors.NewWithTrace(fmt.Errorf("file read: %w", err), watcher.path)
		}
		hasChanged, isLost, err := watcher.read(buffer[:length])
		if err != nil {
			return err
		}
		if hasChanged {
			changed()
		}
		if isLost {
			return altshiftErrors.NewWithTrace(ErrLost, filepath.Dir(watcher.path))
		}
	}
}

// read reports whether, of the events in data, any changed the file, and any lost the directory. Each is a struct
// inotify_event: the watch, the mask, a cookie and the length of the name that follows, padded with NULs.
func (watcher *Watcher) read(data []byte) (bool, bool, error) {
	var hasChanged, isLost bool
	for len(data) > 0 {
		if len(data) < syscall.SizeofInotifyEvent {
			return false, false, altshiftErrors.NewWithTrace(errEvents, len(data))
		}
		mask := binary.NativeEndian.Uint32(data[4:])
		nameLength := binary.NativeEndian.Uint32(data[12:])
		data = data[syscall.SizeofInotifyEvent:]
		if uint64(nameLength) > uint64(len(data)) {
			return false, false, altshiftErrors.NewWithTrace(errEvents, nameLength, len(data))
		}
		name := string(bytes.TrimRight(data[:nameLength], "\x00"))
		data = data[nameLength:]

		switch {
		case mask&syscall.IN_Q_OVERFLOW != 0:
			// events were dropped, the file's perhaps among them
			hasChanged = true
		case mask&lostEvents != 0:
			isLost = true
		case name != watcher.name:
		case mask&syscall.IN_CREATE != 0:
			if info, err := os.Lstat(watcher.path); err == nil && info.Mode()&os.ModeSymlink != 0 {
				hasChanged = true
			}
		case mask&fileEvents != 0:
			hasChanged = true
		}
	}

	return hasChanged, isLost, nil
}
