package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// No socket is supplied. Use the next validation error to distinguish
// decimal numbers from rejected spellings without connecting anywhere.
func TestUpgradeCopyDecimal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		port, major, want string
	}{
		{"056078", "018", "socket directory"},
		{"56078", "020", "--source-major from 14"},
		{"56078", "0x12", "Usage:"},
		{"0xdb0e", "18", "Usage:"},
		{"56_078", "18", "Usage:"},
		{"-1", "18", "Usage:"},
		{"", "18", "Usage:"},
		{"56078", "18", "socket directory"},
	} {
		args := []string{"--stable-copy", "--port", tc.port, "--source-major", tc.major}
		var diag bytes.Buffer
		if got := runCopy(args, io.Discard, &diag); got != 64 || !strings.Contains(diag.String(), tc.want) {
			t.Errorf("%q: exit %d, want %q in %q", args, got, tc.want, diag.String())
		}
	}
}
