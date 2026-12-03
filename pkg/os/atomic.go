package os

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
)

// WriteFileAtomic writes data to path whole or not at all: through a temporary file in the same
// directory, synced and renamed over path, so that a reader never sees it half written. An
// existing file's mode is kept; a new file is readable by its owner only.
func WriteFileAtomic(path string, data []byte) error {
	if path == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("path"))
	}

	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}

	base := filepath.Base(path)
	extension := filepath.Ext(base)
	file, err := os.CreateTemp(filepath.Dir(path), "."+strings.TrimSuffix(base, extension)+"-*"+extension)
	if err != nil {
		return altshiftErrors.NewWithTrace(fmt.Errorf("os create temp: %w", err), path)
	}
	temporaryPath := file.Name()
	defer func() { _ = os.Remove(temporaryPath) }()

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return altshiftErrors.NewWithTrace(fmt.Errorf("file write: %w", err), temporaryPath)
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return altshiftErrors.NewWithTrace(fmt.Errorf("file chmod: %w", err), temporaryPath)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return altshiftErrors.NewWithTrace(fmt.Errorf("file sync: %w", err), temporaryPath)
	}
	if err := file.Close(); err != nil {
		return altshiftErrors.NewWithTrace(fmt.Errorf("file close: %w", err), temporaryPath)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return altshiftErrors.NewWithTrace(fmt.Errorf("os rename: %w", err), temporaryPath, path)
	}

	return nil
}
