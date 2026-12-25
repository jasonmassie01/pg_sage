package planstability

import "github.com/pg-sage/sidecar/internal/sqltoken"

const operatorChars = sqltoken.OperatorChars

type token struct {
	text          string
	ident, quoted bool
}

func tokenize(text string) []token {
	var out []token
	for _, t := range sqltoken.Tokenize(text) {
		out = append(out, token{text: t.Text, ident: t.Ident, quoted: t.Quoted})
	}
	return out
}
