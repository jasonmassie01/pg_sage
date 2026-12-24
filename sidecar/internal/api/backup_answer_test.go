package api

import (
	"github.com/pg-sage/sidecar/internal/backup"
	"strings"
	"testing"
)

// Request parsing is stateless. Authorization and concurrency are separate.
func TestBackupAnswerBoundary(t *testing.T) {
	const pin = `"version":0,"registration_key":"snapshot"`
	for _, tc := range []struct {
		content  string
		disk, ok bool
	}{
		{`"who":"host"`, false, true}, {`"note":""`, false, true},
		{`"who":"own","Who":"host"`, false, false}, {`"seen":{}`, false, false},
		{`"host":false`, true, true}, {`"bytes":1024`, true, true},
		{`"bytes":1024,"host":false`, true, false}, {`"bytes":1024`, false, false},
		{`"who":"own"`, true, false}, {`"note":null`, false, false},
	} {
		p, err := parseBackup([]byte("{"+pin+","+tc.content+"}"), tc.disk)
		if tc.ok != (err == nil) || tc.ok && (p.Key != "snapshot" || p.Version != 0) {
			t.Errorf("%s parsed as %+v, err %v", tc.content, p, err)
		}
	}
	for _, raw := range []string{"", "null", "{}", "[]", `{"who":"host"}`,
		`{"version":-1,"registration_key":"snapshot","who":"own"}`,
		"{" + pin + `,"who":"host"}{}`, strings.Repeat(" ", 10)} {
		if _, err := parseBackup([]byte(raw), false); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestBackupComparisonQuotesOnlyRestoreTargets(t *testing.T) {
	got := backup.CompareSQL("app", `Order "x"`)
	if got != `SELECT count(*) FROM "app"."Order ""x""";` {
		t.Errorf("got %q", got)
	}
}
