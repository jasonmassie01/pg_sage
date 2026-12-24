package recommendation

import "strings"

// SameStatement compares one supported action across two databases. This is
// deliberately stricter than identity matching: preserve quoted case,
// literals, concurrency and IF NOT EXISTS. The selected local bytes are
// still bound by the executor. Never normalize comments or dollar bodies.
func SameStatement(a, b string) bool {
	left, ok := comparableStatement(a)
	if !ok {
		return false
	}
	right, ok := comparableStatement(b)
	return ok && left == right
}

func comparableStatement(s string) (string, bool) {
	const blanks = " \r\t\n\f\v"
	s = strings.Trim(strings.TrimSuffix(strings.Trim(s, blanks), ";"), blanks)
	var b strings.Builder
	var quote byte
	space := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0 || c == '\\' {
			return "", false
		}
		if quote != 0 {
			b.WriteByte(c)
			if c == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i++
					b.WriteByte(c)
				} else {
					quote = 0
				}
			}
			continue
		}
		switch {
		case c == ';' || c == '$' || strings.HasPrefix(s[i:], "--") || strings.HasPrefix(s[i:], "/*"):
			return "", false
		case strings.IndexByte(blanks, c) >= 0:
			space = true
			continue
		case c == '"' || c == '\'':
			quote = c
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteByte(c)
	}
	return b.String(), quote == 0 && b.Len() > 0
}
