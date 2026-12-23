package sync

import (
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
)

func TestDeviceNames(t *testing.T) {
	for _, name := range []string{"laptop", "Ana's Mac", "\u624b\u673a 2", "\u0645\u0643\u062a\u0628", "e\u0301", "\U0001F4F1 phone"} {
		if !validName(name) || cleanName(name) != name {
			t.Errorf("%q is refused", name)
		}
	}
	for name, clean := range map[string]string{
		"": "", "  ": "", "\u3000": "", "\u3164": "", "\u2800": "", "\u200b": "", "\u115f\u1160": "", "\ufe0f": "", "\u0301": "",
		"\u202eenohp": "enohp", "a\nb": "a b", "a\u2028b": "a b", "a\x1b[2Jb": "a[2Jb", "a\u2066b\u2069": "ab",
		"a\u200db": "ab", "a\ue000b": "ab", "a\U000e0041b": "ab", "a\u0378b": "ab", "\xffab": "ab",
	} {
		if validName(name) && name != clean {
			t.Errorf("%q is accepted", name)
		}
		if got := cleanName(name); got != clean {
			t.Errorf("clean %q = %q, want %q", name, got, clean)
		}
	}
	if got := deviceLabel("\u202e a\tb "); got != "a b" {
		t.Errorf("own name = %q", got)
	}
	if got := deviceLabel("\u200b"); !validName(got) {
		t.Errorf("own name = %q", got)
	}
	state := must(e2ee.CreateLog(e2ee.NewAccountKey(), must(e2ee.NewDevice()), "Living Room", 1)).State
	for name, taken := range map[string]bool{"Living Room": true, "living  room": true, "\uff2civingroom": true, "Living Room 2": false} {
		if nameTaken(state, name) != taken {
			t.Errorf("%q taken = %v", name, !taken)
		}
	}
	hidden := must(e2ee.CreateLog(e2ee.NewAccountKey(), must(e2ee.NewDevice()), "\u202e\n", 1)).State
	if got := membersOf(hidden, "")[0]; got.Label != got.Fingerprint || strings.Count(got.Fingerprint, "-") != 2 {
		t.Errorf("member without a name = %+v", got)
	}
}
