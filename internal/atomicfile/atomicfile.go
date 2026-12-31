// Package atomicfile replaces small files such that a crash leaves either the old or the
// new content, never a mixture.
//
// Data flow: the content goes into a temporary file in the same directory, is flushed to
// disk and then renamed over the target. Boundaries: it neither creates directories nor
// serializes writers; callers that write the same path need a lock of their own.
package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Write replaces the file at path with data and gives it the mode perm. After an error the
// old file is unchanged and no temporary file remains.
func Write(path string, data []byte, perm fs.FileMode) error {
	// The same directory, because a rename is atomic only within one file system.
	// CreateTemp uses mode 0600, so secrets are never readable by others, not even briefly.
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		// Before the rename: otherwise a power failure could leave an empty file under
		// the final name.
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
