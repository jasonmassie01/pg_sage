//go:build !windows

package ownerfile

import (
	"errors"
	"os"
)

// Create opens a new private file exclusively.
func Create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}

func check(_ *os.File, info os.FileInfo) error {
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("use mode 600 or 400")
	}
	return nil
}
