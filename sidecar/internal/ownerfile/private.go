// Package ownerfile checks startup credentials on the same handle used for reading.
package ownerfile

import (
	"fmt"
	"io"
	"os"
	"strings"
)

const maxBytes = 4096

// Read accepts only a regular private file. It never includes file contents in errors.
func Read(path, label string) (value string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot open %s", label)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			value, err = "", fmt.Errorf("cannot close %s", label)
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file accessible only to its owner", label)
	}
	if err = check(f, info); err != nil {
		return "", fmt.Errorf("%s must be accessible only to its owner: %w", label, err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("cannot read %s", label)
	}
	if len(data) > maxBytes {
		return "", fmt.Errorf("%s exceeds maximum size", label)
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}
