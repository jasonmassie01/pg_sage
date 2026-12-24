package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDataDirectoryMount(t *testing.T) {
	for _, tc := range []struct {
		source   string
		volatile bool
	}{
		{"/var/lib/docker/volumes/sage_data/_data", false},
		{"/var/lib/docker/volumes/" + strings.Repeat("a", 64) + "/_data", true},
		{"/var/lib/kubelet/pods/x/volumes/kubernetes.io~empty-dir/sage", true},
		{"/srv/pg_sage", false},
	} {
		line := "23 35 1:3 " + tc.source + " /var/lib/pg_sage rw - ext4 /dev/disk rw"
		if got := volatileMount("/var/lib/pg_sage", line); got != tc.volatile {
			t.Fatalf("source %s, volatile=%v", tc.source, got)
		}
	}
	if !volatileMount("/var/lib/pg_sage", "") {
		t.Fatal("no mount looked safe")
	}
}

func TestStartupRefusesNewerSchema(t *testing.T) {
	var h startingHandler
	floor := "3.0.0"
	h.release.Store(&floor)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Install version 3.0.0 or newer") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
