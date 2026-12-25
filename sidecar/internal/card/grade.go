package card

import (
	"regexp"
	"strings"
)

var (
	sentenceEnd = regexp.MustCompile(`[.!?]+(?:\s+|$)`)
	wordRE      = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'’_%…-]*(?:[.,:][0-9]+)*`)
	vowels      = regexp.MustCompile(`[aeiouy]+`)
)

func sentences(text string) []string {
	var out []string
	for _, s := range sentenceEnd.Split(text, -1) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func wordsIn(text string) []string { return wordRE.FindAllString(text, -1) }

// Grade is the Flesch-Kincaid grade of parts, each of which ends a sentence.
// It is a smoke alarm for heavy wording, not proof that a text is clear.
// Replace the owner's names first: they are not hard words to their owner.
func Grade(parts ...string) float64 {
	words, syllables, ends := 0, 0, 0
	for _, part := range parts {
		for _, s := range sentences(part) {
			ends++
			for _, w := range wordsIn(s) {
				words++
				syllables += countSyllables(w)
			}
		}
	}
	if words == 0 {
		return 0
	}
	perSentence := float64(words) / float64(ends)
	return 0.39*perSentence + 11.8*float64(syllables)/float64(words) - 15.59
}

// countSyllables counts vowel groups, without a silent final e or ed. A
// number counts as one syllable.
func countSyllables(word string) int {
	w := strings.ToLower(word)
	n := len(vowels.FindAllString(w, -1))
	silentE := strings.HasSuffix(w, "e") && !strings.HasSuffix(w, "le")
	silentEd := strings.HasSuffix(w, "ed") && !strings.HasSuffix(w, "ted") &&
		!strings.HasSuffix(w, "ded")
	if silentE || silentEd {
		n--
	}
	return max(n, 1)
}
