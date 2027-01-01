package migration

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Parsing the integer tokens alone does not check sequence bounds. Read the
// same small subset on both builds and keep unresolved ownership for review.
var sequenceDeclaration = regexp.MustCompile(
	`(?i)^CREATE (?:(?:TEMP(?:ORARY)?|UNLOGGED) )?SEQUENCE (?:IF NOT EXISTS )?` +
		qualifiedRE + `(?: (.+))?$`)

func validSequenceOptions(sql string) bool {
	m := sequenceDeclaration.FindStringSubmatch(sql)
	if m == nil {
		return false
	}
	for _, name := range m[1:3] {
		if name != "" && (name[0] == '$' || name[0] >= '0' && name[0] <= '9') {
			return false
		}
	}
	t := scriptTokens(strings.Fields(strings.ToLower(m[3])))
	seen := make(map[string]bool)
	num := map[string]int64{"increment": 1, "cache": 1}
	typ := "bigint"
	for len(t) > 0 {
		no := t.take("no")
		if len(t) == 0 || seen[t[0]] {
			return false
		}
		key := t[0]
		seen[key], t = true, t[1:]
		if key == "cycle" || no && (key == "minvalue" || key == "maxvalue") {
			continue
		}
		if no || len(t) == 0 {
			return false
		}
		switch key {
		case "as":
			typ, t = t[0], t[1:]
		case "cache", "minvalue", "maxvalue", "increment", "start":
			n, ok := sequenceInteger(&t, key)
			if !ok {
				return false
			}
			num[key] = n
		default:
			return false
		}
	}
	return validSequenceBounds(typ, num)
}

func sequenceInteger(t *scriptTokens, key string) (int64, bool) {
	switch key {
	case "increment":
		t.take("by")
	case "start":
		t.take("with")
	}
	if len(*t) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt((*t)[0], 10, 64)
	*t = (*t)[1:]
	return n, err == nil
}

func validSequenceBounds(typ string, num map[string]int64) bool {
	var lo, hi int64
	switch typ {
	case "smallint", "int2":
		lo, hi = math.MinInt16, math.MaxInt16
	case "integer", "int", "int4":
		lo, hi = math.MinInt32, math.MaxInt32
	case "bigint", "int8":
		lo, hi = math.MinInt64, math.MaxInt64
	default:
		return false
	}
	minValue, maxValue := lo, hi
	if num["increment"] > 0 {
		minValue = 1
	} else {
		maxValue = -1
	}
	if n, ok := num["minvalue"]; ok {
		minValue = n
	}
	if n, ok := num["maxvalue"]; ok {
		maxValue = n
	}
	start, explicit := num["start"]
	return num["increment"] != 0 && num["cache"] > 0 &&
		lo <= minValue && minValue < maxValue && maxValue <= hi &&
		(!explicit || minValue <= start && start <= maxValue)
}
