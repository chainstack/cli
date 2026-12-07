package cli

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/chainstack/cli/internal/chainstack"
)

// maxNameLength is the most characters the API takes in a node's or a
// project's name, counted after it trims the ends.
const maxNameLength = 255

// checkName refuses a name, already trimmed, that the API would refuse for its
// length, and one with nothing visible in it, such as only zero-width spaces,
// which the API takes but nobody can read. The error doesn't repeat the name.
func checkName(kind, name string) error {
	if n := utf8.RuneCountInString(name); n > maxNameLength {
		return chainstack.Invalid(fmt.Sprintf("--name is %d characters; a %s's name can have at most %d", n, kind, maxNameLength),
			"Pass a shorter name.")
	}
	if !strings.ContainsFunc(name, visible) {
		return chainstack.Invalid("--name has no visible characters",
			fmt.Sprintf("Pass a name people can read for the %s.", kind))
	}
	return nil
}

// visible reports whether r shows when printed: a letter, digit, punctuation
// or symbol, not a space, a zero-width or format character, or a lone mark.
// Some letters and symbols are blank too — the Hangul fillers, which Unicode
// marks as default-ignorable, the blank Braille pattern, and the object
// replacement character, which some fonts draw as nothing — and are the usual
// way to make a name that looks empty.
func visible(r rune) bool {
	return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) &&
		!unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) && r != brailleBlank && r != objectReplacement
}

// brailleBlank is U+2800 BRAILLE PATTERN BLANK, a symbol with no dots.
const brailleBlank = '\u2800'

// objectReplacement is U+FFFC OBJECT REPLACEMENT CHARACTER, a symbol that
// stands for an embedded object; some terminal fonts draw nothing for it.
const objectReplacement = '\ufffc'
