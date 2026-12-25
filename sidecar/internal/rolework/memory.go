// Package rolework limits an approved sort setting to a single role in
// one database. A per-statement hint is not evidence for changing a default.
package rolework

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/provider"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

type Sample struct {
	Database, Role                        string
	OID, Connections                      int
	PriorKB, Calls, Bytes, Epoch, Dealloc int64
	Prior                                 *string
	Queries                               []int64
	TotalCalls, TotalBytes                int64
}

type Proposal struct {
	Sample
	MB int
}

func Ceiling(ram int64, slots, limit int) int {
	if ram <= 0 || slots <= 0 || limit < 0 {
		return 0
	}
	if limit == 0 {
		limit = config.DefaultTunerWorkMemMaxMB
	}
	return int(min(int64(limit), ram/20>>20, ram/4/int64(slots)>>20))
}

var adminRole = regexp.MustCompile(provider.AdminRolePattern)

func Offer(x Sample, ram int64, limit int) (Proposal, bool) {
	cap := Ceiling(ram, x.Connections, limit)
	if cap < 1 || x.PriorKB < 64 || x.PriorKB > int64(cap)*512 ||
		x.Database == "" || x.Role == "" || x.OID < 1 || x.Epoch <= 0 || x.Dealloc < 0 ||
		strings.HasPrefix(x.Role, "pg_") || x.Role == "postgres" || adminRole.MatchString(x.Role) ||
		len(x.Queries) == 0 || len(x.Queries) > 128 || x.Bytes < 10<<30 || x.Calls <= 0 {
		return Proposal{}, false
	}
	if x.Prior != nil {
		if kb, ok := Kilobytes(*x.Prior); !ok || kb != x.PriorKB {
			return Proposal{}, false
		}
	}
	return Proposal{Sample: x, MB: cap}, true
}

// Kilobytes accepts whole values in the units used for work_mem. Restrict
// to a faithful rollback: a prior custom spelling needs manual review.
func Kilobytes(value string) (int64, bool) {
	mul := int64(1)
	switch {
	case strings.HasSuffix(value, "MB"):
		mul = 1024
		value = strings.TrimSuffix(value, "MB")
	case strings.HasSuffix(value, "kB"):
		value = strings.TrimSuffix(value, "kB")
	case strings.HasSuffix(value, "GB"):
		mul = 1 << 20
		value = strings.TrimSuffix(value, "GB")
	}
	n, err := strconv.ParseUint(value, 10, 31)
	kb := int64(n) * mul
	return kb, err == nil && kb >= 64 && kb < 1<<31
}

func prefix(role, db string) string {
	return "ALTER ROLE " + sanitize.QuoteIdentifier(role) + " IN DATABASE " + sanitize.QuoteIdentifier(db)
}

func (p Proposal) Statement() string {
	return fmt.Sprintf("%s SET work_mem = '%dMB'", prefix(p.Role, p.Database), p.MB)
}

func (p Proposal) Undo() string {
	if p.Prior == nil {
		return prefix(p.Role, p.Database) + " RESET work_mem"
	}
	return prefix(p.Role, p.Database) + " SET work_mem = " + sanitize.QuoteLiteral(*p.Prior)
}
