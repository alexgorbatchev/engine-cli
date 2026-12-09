package track

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// builtinAcronyms are common DJ/music abbreviations preserved in uppercase by smart title case.
var builtinAcronyms = map[string]bool{
	"AM": true, "BPM": true, "CD": true, "DJ": true, "DNB": true,
	"EP": true, "FM": true, "HD": true, "HQ": true, "ID": true,
	"II": true, "III": true, "IV": true, "IX": true, "LA": true,
	"LP": true, "MC": true, "NYC": true, "TV": true, "UK": true,
	"US": true, "USA": true, "VI": true, "VII": true, "VIII": true,
	"VIP": true, "VS": true, "XI": true, "XII": true,
}

// minorWords stay lowercase in the middle of a title unless they follow a major separator.
var minorWords = map[string]bool{
	"a": true, "an": true, "and": true, "as": true, "at": true,
	"but": true, "by": true, "en": true, "for": true, "from": true,
	"if": true, "in": true, "nor": true, "of": true, "on": true,
	"or": true, "per": true, "the": true, "to": true, "v": true,
	"v.": true, "via": true, "vs": true, "vs.": true, "with": true,
	"x": true,
}

// featuringWords always stay lowercase (even immediately after "(" or "[").
var featuringWords = map[string]bool{
	"feat": true, "feat.": true, "ft": true, "ft.": true, "featuring": true,
}

type smartCaseResult struct {
	After   string
	KeptBy  string // spelling from keep-as-written that kept this value or a token in it
	WouldBe string // what the recipe would have written without the keep-as-written list
	WasKept bool
}

type textToken struct {
	text   string
	isWord bool
}

func tokenizeForCase(s string) []textToken {
	var tokens []textToken
	runes := []rune(s)
	n := len(runes)
	i := 0
	for i < n {
		if isWordStart(runes[i]) {
			start := i
			for i < n && isWordPart(runes, i) {
				i++
			}
			// Include trailing dot on abbreviations like "feat.", "ft.", "vs."
			if i < n && runes[i] == '.' {
				cand := strings.ToLower(string(runes[start : i+1]))
				if featuringWords[cand] || minorWords[cand] {
					i++
				}
			}
			tokens = append(tokens, textToken{text: string(runes[start:i]), isWord: true})
		} else {
			start := i
			for i < n && !isWordStart(runes[i]) {
				i++
			}
			tokens = append(tokens, textToken{text: string(runes[start:i]), isWord: false})
		}
	}
	return tokens
}

func isWordStart(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isWordPart(runes []rune, i int) bool {
	r := runes[i]
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	if (r == '\'' || r == '’') && i > 0 && i+1 < len(runes) && unicode.IsLetter(runes[i-1]) && unicode.IsLetter(runes[i+1]) {
		return true
	}
	return false
}

func hasLetters(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func isAllUpperText(s string) bool {
	letters := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
			if !unicode.IsUpper(r) {
				return false
			}
		}
	}
	return letters > 0
}

func isAllLowerText(s string) bool {
	letters := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
			if !unicode.IsLower(r) {
				return false
			}
		}
	}
	return letters > 0
}

func isMixedCaseToken(s string) bool {
	hasUpper, hasLower := false, false
	for _, r := range s {
		if unicode.IsUpper(r) {
			hasUpper = true
		} else if unicode.IsLower(r) {
			hasLower = true
		}
	}
	return hasUpper && hasLower
}

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func isConsonantAcronym(s string) bool {
	runes := []rune(s)
	if len(runes) < 2 || len(runes) > 4 {
		return false
	}
	for _, r := range runes {
		if !unicode.IsUpper(r) {
			return false
		}
		switch r {
		case 'A', 'E', 'I', 'O', 'U', 'Y':
			return false
		}
	}
	return true
}

func isMajorBoundary(sep string) bool {
	for _, r := range sep {
		switch r {
		case ':', '-', '–', '—', '(', '[', '/', '!', '?':
			return true
		}
	}
	return false
}

func titleWord(word string, tag language.Tag) string {
	lower := cases.Lower(tag).String(word)
	// Handle apostrophe contractions like "I'LL" -> "I'll", "DON'T" -> "Don't", "O'CONNOR" -> "O'Connor"
	if idx := strings.IndexAny(lower, "'’"); idx > 0 && idx < len(lower)-1 {
		prefix := lower[:idx]
		sep := lower[idx : idx+1]
		if lower[idx] != '\'' {
			// Multi-byte curly apostrophe ’
			r := []rune(lower[idx:])[0]
			sep = string(r)
		}
		suffix := lower[idx+len(sep):]
		titlePrefix := cases.Title(tag).String(prefix)
		switch suffix {
		case "s", "t", "ll", "re", "ve", "m", "d":
			return titlePrefix + sep + suffix
		default:
			return titlePrefix + sep + cases.Title(tag).String(suffix)
		}
	}
	return cases.Title(tag).String(lower)
}

func runSmartTitle(source string, tag language.Tag, keepMap map[string]string) (string, string) {
	if !hasLetters(source) {
		return source, ""
	}
	// Whole-value keep-as-written check first.
	if kept, ok := keepMap[strings.ToLower(strings.TrimSpace(source))]; ok && strings.TrimSpace(source) == kept {
		return source, kept
	}
	tokens := tokenizeForCase(source)
	wordIndexes := make([]int, 0, len(tokens))
	for i, tok := range tokens {
		if tok.isWord {
			wordIndexes = append(wordIndexes, i)
		}
	}
	if len(wordIndexes) == 0 {
		return source, ""
	}
	firstWord := wordIndexes[0]
	lastWord := wordIndexes[len(wordIndexes)-1]
	matchedKeep := ""

	var b strings.Builder
	b.Grow(len(source))
	for i, tok := range tokens {
		if !tok.isWord {
			b.WriteString(tok.text)
			continue
		}
		raw := tok.text
		low := strings.ToLower(raw)
		if kept, ok := keepMap[low]; ok {
			b.WriteString(kept)
			if matchedKeep == "" {
				matchedKeep = kept
			}
			continue
		}
		// Featuring tokens always stay lowercase.
		if featuringWords[low] {
			b.WriteString(low)
			continue
		}
		// Preserve tokens with digits (IC3PEAK, 2CELLOS, deadmau5, 808) or internal mixed case.
		if hasDigit(raw) || isMixedCaseToken(raw) {
			b.WriteString(raw)
			continue
		}
		// Preserve known DJ/music acronyms and 2-4 letter consonant acronyms (VCL, EP, DJ, etc.).
		if isAllUpperText(raw) && (builtinAcronyms[raw] || isConsonantAcronym(raw)) {
			b.WriteString(raw)
			continue
		}
		atBoundary := i == firstWord || i == lastWord || (i > 0 && isMajorBoundary(tokens[i-1].text))
		if !atBoundary && minorWords[low] {
			b.WriteString(low)
			continue
		}
		b.WriteString(titleWord(raw, tag))
	}
	return b.String(), matchedKeep
}

// applySmartCase applies "smart_title" or "fix_case" and reports when a keep-as-written entry kept the value.
func applySmartCase(recipe, source string, tag language.Tag, keepList []string) smartCaseResult {
	if recipe == "fix_case" {
		if !isAllUpperText(source) && !isAllLowerText(source) {
			return smartCaseResult{After: source}
		}
	}
	keepMap := make(map[string]string, len(keepList))
	for _, s := range keepList {
		keepMap[strings.ToLower(s)] = s
	}
	withKeep, keptBy := runSmartTitle(source, tag, keepMap)
	if len(keepMap) == 0 || keptBy == "" {
		return smartCaseResult{After: withKeep}
	}
	withoutKeep, _ := runSmartTitle(source, tag, nil)
	if withoutKeep != withKeep {
		return smartCaseResult{
			After:   withKeep,
			KeptBy:  keptBy,
			WouldBe: withoutKeep,
			WasKept: true,
		}
	}
	return smartCaseResult{After: withKeep}
}
