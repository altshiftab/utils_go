package file_watcher

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const (
	name = "watched.txt"
	// quiet is how long nothing is told of for it to count as nothing.
	quiet = 100 * time.Millisecond
	// late is how long a change may take to be told of before the test gives up.
	late = 5 * time.Second
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// start runs a watcher of path, returning what it calls and how it ended.
func start(t *testing.T, ctx context.Context, path string) (<-chan struct{}, <-chan error) { //nolint:revive // t goes first in a test's helper
	t.Helper()

	watcher, err := New(path)
	must(t, err)
	changes, ended := make(chan struct{}, 100), make(chan error, 1)
	go func() { ended <- watcher.Run(ctx, func() { changes <- struct{}{} }) }()

	return changes, ended
}

func TestRun(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		// absent is whether the file is not there at first.
		absent bool
		do     func(t *testing.T, directory string)
		want   bool
	}{
		{name: "nothing", do: func(*testing.T, string) {}},
		{
			name: "written in place",
			do: func(t *testing.T, directory string) {
				must(t, os.WriteFile(filepath.Join(directory, name), []byte("new"), 0o600))
			},
			want: true,
		},
		{
			name: "replaced by a rename",
			do: func(t *testing.T, directory string) {
				must(t, os.WriteFile(filepath.Join(directory, ".new"), []byte("new"), 0o600))
				must(t, os.Rename(filepath.Join(directory, ".new"), filepath.Join(directory, name)))
			},
			want: true,
		},
		{
			name:   "made",
			absent: true,
			do: func(t *testing.T, directory string) {
				must(t, os.WriteFile(filepath.Join(directory, name), []byte("new"), 0o600))
			},
			want: true,
		},
		{
			name:   "made as a symbolic link",
			absent: true,
			do:     func(t *testing.T, directory string) { must(t, os.Symlink("elsewhere", filepath.Join(directory, name))) },
			want:   true,
		},
		{name: "removed", do: func(t *testing.T, directory string) { must(t, os.Remove(filepath.Join(directory, name))) }, want: true},
		{
			name: "moved away",
			do: func(t *testing.T, directory string) {
				must(t, os.Rename(filepath.Join(directory, name), filepath.Join(directory, "old")))
			},
			want: true,
		},
		{
			name: "read",
			do: func(t *testing.T, directory string) {
				_, err := os.ReadFile(filepath.Join(directory, name))
				must(t, err)
			},
		},
		{
			name: "another file written",
			do: func(t *testing.T, directory string) {
				must(t, os.WriteFile(filepath.Join(directory, name+".swp"), []byte("new"), 0o600))
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			directory := t.TempDir()
			if !testCase.absent {
				must(t, os.WriteFile(filepath.Join(directory, name), []byte("old"), 0o600))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			changes, ended := start(t, ctx, filepath.Join(directory, name))

			testCase.do(t, directory)

			if testCase.want {
				select {
				case <-changes:
				case <-time.After(late):
					t.Fatal("the change was not told of")
				}
			}
			select {
			case <-changes:
				t.Error("told of a change too many")
			case <-time.After(quiet):
			}

			cancel()
			if err := <-ended; err != nil {
				t.Errorf("run: %v", err)
			}
		})
	}
}

// A file being written is told of once the writer closes it, not while it is cut short.
func TestRunWaitsForTheWriter(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), name)
	must(t, os.WriteFile(path, []byte("old"), 0o600))
	changes, _ := start(t, t.Context(), path)

	file, err := os.Create(path)
	must(t, err)
	_, err = file.WriteString("half")
	must(t, err)
	select {
	case <-changes:
		t.Fatal("told of a file half written")
	case <-time.After(quiet):
	}
	must(t, file.Close())
	select {
	case <-changes:
	case <-time.After(late):
		t.Fatal("the change was not told of")
	}
}

// What changes between New and Run is not missed.
func TestRunTellsOfWhatCameBefore(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), name)
	watcher, err := New(path)
	must(t, err)
	must(t, os.WriteFile(path, []byte("new"), 0o600))

	changes := make(chan struct{}, 1)
	go func() { _ = watcher.Run(t.Context(), func() { changes <- struct{}{} }) }()
	select {
	case <-changes:
	case <-time.After(late):
		t.Fatal("the change was not told of")
	}
}

func TestRunLosesTheDirectory(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		do   func(directory string) error
	}{
		{name: "removed", do: os.Remove},
		{name: "moved", do: func(directory string) error { return os.Rename(directory, directory+"-moved") }},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			directory := filepath.Join(t.TempDir(), "directory")
			must(t, os.Mkdir(directory, 0o700))
			_, ended := start(t, t.Context(), filepath.Join(directory, name))
			must(t, testCase.do(directory))
			select {
			case err := <-ended:
				if !errors.Is(err, ErrLost) {
					t.Errorf("run: %v, want %v", err, ErrLost)
				}
			case <-time.After(late):
				t.Fatal("the directory was watched on")
			}
		})
	}
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(file, nil, 0o600))
	for _, path := range []string{"", filepath.Join(t.TempDir(), "none", name), filepath.Join(file, name)} {
		if _, err := New(path); err == nil {
			t.Errorf("watched %q", path)
		}
	}
}

func TestRunWithoutCallback(t *testing.T) {
	t.Parallel()

	watcher, err := New(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := watcher.Run(t.Context(), nil); err == nil {
		t.Error("ran with nothing to call")
	}
	if err := watcher.Close(); err == nil {
		t.Error("Run left the watcher open")
	}
}

func TestRead(t *testing.T) {
	t.Parallel()

	event := func(mask uint32, name string, padding int) []byte {
		data := make([]byte, syscall.SizeofInotifyEvent, syscall.SizeofInotifyEvent+len(name)+padding)
		binary.NativeEndian.PutUint32(data[4:], mask)
		binary.NativeEndian.PutUint32(data[12:], uint32(len(name)+padding)) //nolint:gosec // short
		return append(append(data, name...), make([]byte, padding)...)
	}

	testCases := []struct {
		name        string
		data        []byte
		wantChanged bool
		wantLost    bool
		wantErr     error
	}{
		{name: "none"},
		{name: "the file's", data: event(syscall.IN_CLOSE_WRITE, name, 5), wantChanged: true},
		{name: "another's, then the file's", data: append(event(syscall.IN_CLOSE_WRITE, "other", 3), event(syscall.IN_DELETE, name, 5)...), wantChanged: true},
		{name: "the file's, then another's", data: append(event(syscall.IN_CLOSE_WRITE, name, 5), event(syscall.IN_DELETE, "other", 3)...), wantChanged: true},
		{name: "a name it begins with", data: event(syscall.IN_CLOSE_WRITE, name+"x", 4)},
		{name: "events dropped", data: event(syscall.IN_Q_OVERFLOW, "", 0), wantChanged: true},
		{name: "unmounted", data: event(syscall.IN_UNMOUNT, "", 0), wantLost: true},
		{name: "a header cut short", data: event(syscall.IN_DELETE, "", 0)[:10], wantErr: errEvents},
		{name: "a name cut short", data: event(syscall.IN_DELETE, name, 5)[:20], wantErr: errEvents},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			watcher := &Watcher{path: filepath.Join(t.TempDir(), name), name: name}
			hasChanged, isLost, err := watcher.read(testCase.data)
			if hasChanged != testCase.wantChanged || isLost != testCase.wantLost || !errors.Is(err, testCase.wantErr) {
				t.Errorf("read = %t, %t, %v", hasChanged, isLost, err)
			}
		})
	}
}
