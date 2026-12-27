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

// The dashes and the apostrophes written as the ones of a keyboard, "-" and "'".
const (
	LongDashes  = "‐‑‒–—―−"
	Apostrophes = "‘’‚‛"
)

// keptLetters are the letters with an accent the names for the Switch have always kept.
const keptLetters = "áéíóú"

// plainLetters writes the letters with marks the names for the Switch do not keep without them, so
// "Épée" is "Epée" and not "pée", and the apostrophes and spaces as the ones of a keyboard (#266).
// Everything else stays as it is.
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
		// an accent alone is an apostrophe too ("Let´s")
		if r == '´' || strings.ContainsRune(Apostrophes, r) {
			out.WriteByte('\'')
			continue
		}
		if unicode.Is(unicode.Zs, r) {
			out.WriteByte(' ')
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

// plainDashes writes the long dashes of a name as "-", so "Bee – Hive" is "Bee - Hive" (#266). A name
// with letters the names for the Switch drop (Japanese, Korean) stays as it is, for safeName to drop its
// dashes too: they would be left with nothing next to them.
func plainDashes(name string) string {
	for _, r := range name {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return name
		}
	}
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(LongDashes, r) {
			return '-'
		}
		return r
	}, name)
}
