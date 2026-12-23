package sync

import (
	"cmp"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
)

// The user decides by a device's name, and the other side chooses it. A name that shows nothing, or that changes how the
// text around it reads, is not accepted. A name can still imitate another one with similar letters: the fingerprint of
// the keys is what tells two devices apart.

// hiddenRune reports characters that show nothing of their own or reorder the text: control, format, line separator,
// private and unassigned characters, variation selectors and the fillers Unicode counts as letters or symbols.
func hiddenRune(r rune) bool {
	return !unicode.IsGraphic(r) || r == '\u2800' ||
		unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

func validName(name string) bool {
	return utf8.ValidString(name) && !strings.ContainsFunc(name, hiddenRune) &&
		strings.ContainsFunc(name, func(r rune) bool { return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) })
}

// ValidDeviceLabel reports whether a name may be shown as it is and fits the key log.
func ValidDeviceLabel(label string) bool { return len(label) <= e2ee.MaxLabelBytes && validName(label) }

// cleanName is the part of a name that may be shown, or "".
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case hiddenRune(r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, name)
	if name = strings.Join(strings.Fields(name), " "); !validName(name) {
		return ""
	}
	return name
}

// deviceLabel is the name this device joins with.
func deviceLabel(label string) string {
	if label = cleanName(label); label == "" {
		host, _ := os.Hostname()
		label = cleanName(host)
	}
	return cmp.Or(label, "NexTerm")
}

// memberName is the name of a device that is a member already, whatever it was added with.
func memberName(member e2ee.Member) string {
	return cmp.Or(cleanName(member.Label), member.Fingerprint())
}

// nameTaken reports whether a member has a name that reads the same.
func nameTaken(state *e2ee.State, name string) bool {
	return slices.ContainsFunc(state.Members(), func(member e2ee.Member) bool { return nameKey(member.Label) == nameKey(name) })
}

// nameKey is the same for names that differ only in case, width or spaces.
func nameKey(name string) string {
	return strings.ReplaceAll(cases.Fold().String(norm.NFKC.String(cleanName(name))), " ", "")
}
