package process

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// SpelledLetters are the letters that are not a plain letter with marks, written in ASCII.
var SpelledLetters = map[rune]string{
	'ß': "ss", 'ẞ': "SS", 'æ': "ae", 'Æ': "AE", 'œ': "oe", 'Œ': "OE", 'ø': "o", 'Ø': "O", 'đ': "d", 'Đ': "D",
	'ð': "d", 'Ð': "D", 'þ': "th", 'Þ': "Th", 'ł': "l", 'Ł': "L", 'ı': "i", 'ĸ': "k",
}

// keptLetters are the letters with an accent the names for the Switch have always kept.
const keptLetters = "áéíóú"

// plainLetters writes the letters with marks the names for the Switch do not keep without them, so
// "Épée" is "Epée" and not "pée" (#266). Everything else stays as it is.
func plainLetters(name string) string {
	var out strings.Builder
	for _, r := range name {
		if r <= unicode.MaxASCII || strings.ContainsRune(keptLetters, r) {
			out.WriteRune(r)
			continue
		}
		if spelled, ok := SpelledLetters[r]; ok {
			out.WriteString(spelled)
			continue
		}
		// the letter is the first of its parts, its marks the others
		letter := []rune(norm.NFD.String(string(r)))[0]
		if letter <= unicode.MaxASCII && unicode.IsLetter(letter) {
			r = letter
		}
		out.WriteRune(r)
	}
	return out.String()
}
