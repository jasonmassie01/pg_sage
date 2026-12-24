package main

import (
	"os"
	osexec "os/exec"
	"runtime"
	"testing"

	"github.com/pg-sage/sidecar/internal/ownerfile"
)

// The inherited Windows ACL and os.Chmod do not model a readable group on NTFS.
func shareTestFile(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if err := osexec.Command("icacls", path, "/grant", "*S-1-5-32-545:R").Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
}

func writeTestOwnerFile(path string, body []byte) error {
	f, err := ownerfile.Create(path)
	if os.IsExist(err) {
		return os.WriteFile(path, body, 0600)
	}
	if err != nil {
		return err
	}
	if _, err = f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
