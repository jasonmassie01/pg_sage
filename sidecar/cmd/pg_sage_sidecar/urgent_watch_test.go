package main

import (
	"github.com/pg-sage/sidecar/internal/selfmonitor"
	"testing"
	"time"
)

func TestImmediateWriteProblemRequiresPrimary(t *testing.T) {
	now := time.Now()
	s := selfmonitor.WritePressure{Code: "25006", At: now}
	if p := writeProblem(s, now, false); p.Active {
		t.Fatal("replica opened incident")
	}
	if p := writeProblem(s, now, true); !p.Active || p.Signal != "disk_almost_full" {
		t.Fatal(p)
	}
	s.Code = "53100"
	if p := writeProblem(s, now, false); !p.Active {
		t.Fatal("missing immediate disk incident")
	}
	s.Saved = now.Add(time.Second)
	if !writeProblem(s, now.Add(29*time.Minute), true).Active {
		t.Fatal("cut short")
	}
	if writeProblem(s, now.Add(30*time.Minute), true).Active {
		t.Fatal("never recovered")
	}
	s.Saved = time.Time{}
	if !writeProblem(s, now.Add(time.Hour), true).Active {
		t.Fatal("false clear without writes")
	}
}

func TestReadOnlyDoesNotEraseDiskOrClearItPrematurely(t *testing.T) {
	at := time.Unix(86400, 0)
	disk := selfmonitor.WritePressure{Code: "53100", At: at, Saved: at.Add(time.Minute)}
	last := selfmonitor.WritePressure{Code: "25006", At: at.Add(28 * time.Minute)}
	now := at.Add(29 * time.Minute)
	if p := preferredWriteProblem(last, disk, now, true); !p.Active ||
		p.Title != writeProblem(disk, now, false).Title {
		t.Fatalf("lost stronger evidence: %+v", p)
	}
	now = at.Add(31 * time.Minute)
	if p := preferredWriteProblem(last, disk, now, true); !p.Active ||
		p.Title != writeProblem(last, now, true).Title {
		t.Fatalf("missed continuing read-only pressure: %+v", p)
	}
	if p := preferredWriteProblem(last, disk, now, false); !p.Known || p.Active {
		t.Fatalf("replica read-only blocked disk recovery: %+v", p)
	}
	disk.Saved = time.Time{}
	if p := preferredWriteProblem(last, disk, now, true); !p.Active ||
		p.Title != writeProblem(disk, now, false).Title {
		t.Fatalf("cleared disk without a successful save: %+v", p)
	}
}
