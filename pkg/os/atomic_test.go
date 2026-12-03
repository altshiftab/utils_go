package os

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomic(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		existing *os.FileMode
		wantMode os.FileMode
	}{
		{name: "a new file is its owner's", wantMode: 0o600},
		{name: "an existing file keeps its mode", existing: new(os.FileMode(0o644)), wantMode: 0o644},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "placement.json")
			if testCase.existing != nil {
				if err := os.WriteFile(path, []byte("old"), *testCase.existing); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, *testCase.existing); err != nil {
					t.Fatal(err)
				}
			}

			if err := WriteFileAtomic(path, []byte("new")); err != nil {
				t.Fatalf("write: %v", err)
			}

			data, err := os.ReadFile(path)
			if err != nil || string(data) != "new" {
				t.Errorf("read back %q, %v; want %q", data, err, "new")
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != testCase.wantMode {
				t.Errorf("mode %v, %v; want %v", info.Mode().Perm(), err, testCase.wantMode)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Errorf("the directory holds %d entries, %v; want only the file", len(entries), err)
			}
		})
	}
}

func TestWriteFileAtomicFails(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		path func(t *testing.T) string
	}{
		{name: "a directory that does not exist", path: func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing", "x.json") }},
		{name: "no path", path: func(*testing.T) string { return "" }},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if err := WriteFileAtomic(testCase.path(t), []byte("x")); err == nil {
				t.Error("expected an error")
			}
		})
	}
}
