package sqlident

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode/utf8"
)

const identifierLimit = 63

// IndexName keeps existing partition-plan names stable. The hash includes every
// column even when the readable part of the identifier has to be shortened.
func IndexName(table string, cols []string) string {
	if !validPart(table) || len(cols) == 0 {
		return ""
	}
	for _, col := range cols {
		if !validPart(col) {
			return ""
		}
	}
	name := table + "_" + strings.Join(cols, "_") + "_fk_idx"
	if len(name) <= identifierLimit {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return withSuffix(name, "_"+hex.EncodeToString(sum[:4])+"_fk_idx")
}

func validPart(s string) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func withSuffix(name, suffix string) string {
	if size := identifierLimit - len(suffix); len(name) > size {
		name = name[:size]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
	}
	return name + suffix
}

// AvailableIndexName returns no name if all nine choices in this schema are taken.
func AvailableIndexName(table string, cols []string, taken map[string]bool) string {
	base := IndexName(table, cols)
	if base == "" || !taken[base] {
		return base
	}
	for i := 2; i <= 9; i++ {
		name := withSuffix(base, "_"+strconv.Itoa(i))
		if !taken[name] {
			return name
		}
	}
	return ""
}
