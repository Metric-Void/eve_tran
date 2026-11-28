package translation

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Conservative literal checks, not a claim of semantic equivalence. Ambiguous
// ordinary words/acronyms are left to sense-aware translation, not forced copies.
var protectedSpans = regexp.MustCompile("(?i)\\b[a-z][a-z0-9+.-]*://[^\\s<>\"']+|`[^`\\r\\n]+`|<[^<>\\r\\n]+>|\\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\\b|[-+]?[0-9]+(?:[.,][0-9]+)*(?:%|‰)?")
var markupSpans = regexp.MustCompile(`<[^<>\r\n]+>`)

func validateProtected(original, translated string) error {
	count := func(text string) map[string]int {
		out := map[string]int{}
		for _, value := range protectedSpans.FindAllString(text, -1) {
			if strings.Contains(value, "://") {
				// Sentence punctuation is not part of a bare URL.
				value = strings.TrimRight(value, ".,!?;:。！？；，")
			}
			out[value]++
		}
		return out
	}
	have := count(translated)
	for value, required := range count(original) {
		if have[value] != required {
			return errors.New("translated output changed protected content")
		}
	}
	if !slices.Equal(markupSpans.FindAllString(original, -1), markupSpans.FindAllString(translated, -1)) {
		return errors.New("translated output changed markup structure")
	}
	return nil
}
