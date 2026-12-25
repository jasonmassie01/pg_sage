package ownerfile

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPrivateFileLifecycle(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "private")
	if _, err := Read(p, "key"); err == nil || !strings.Contains(err.Error(), "cannot open") {
		t.Fatal(err)
	}
	if _, err := Read(dir, "dir"); err == nil {
		t.Fatal("opened directory")
	}
	f, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(strings.Repeat("x", 4094) + "\r\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Read(p, "key")
	if err != nil || got != strings.Repeat("x", 4094) {
		t.Fatalf("read %d: %v", len(got), err)
	}
	if err = os.WriteFile(p, []byte(strings.Repeat("Z", 4097)), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err = Read(p, "key"); err == nil || got != "" ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("size gate: %v", err)
	}
}

func TestPrivateFileConcurrentCreate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			f, err := Create(p)
			results <- err == nil
			if err == nil {
				if err = f.Close(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	close(results)
	wins := 0
	for won := range results {
		if won {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("successful creates: %d", wins)
	}
}
