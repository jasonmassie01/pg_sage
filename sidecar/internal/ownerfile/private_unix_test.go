//go:build !windows

package ownerfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGroupReadableFileRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(p, "key"); got != "" || err == nil {
		t.Fatal("read wide file")
	}
	if err := os.Chmod(p, 0400); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(p, "key"); got != "fixture" || err != nil {
		t.Fatalf("private: %v", err)
	}
}
