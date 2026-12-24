package terminal

import (
	"fmt"
	"strings"
	"testing"
)

func resizeTestLines(count int) string {
	lines := make([]string, count)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d", i)
	}
	return strings.Join(lines, "\r\n")
}

func requireScreen(t *testing.T, s *screen, wantRow int, want ...string) {
	t.Helper()
	for len(want) < s.rows {
		want = append(want, "")
	}
	if got := s.text(); got != strings.Join(want, "\n") {
		t.Fatalf("screen = %q, want %q", strings.Split(got, "\n"), want)
	}
	if row, _ := s.cursor(); row != wantRow {
		t.Fatalf("cursor row = %d, want %d", row, wantRow)
	}
}

// A shorter terminal gives up the free rows below the cursor before any text moves to the history, as xterm.js does.
func TestShrinkKeepsTextAboveFreeRows(t *testing.T) {
	s := newScreen(20, 24, 100)
	s.write([]byte("one\r\ntwo\r\n$ "))
	s.resize(20, 8)
	requireScreen(t, s, 2, "one", "two", "$")
	if got := s.scrollbackLen(); got != 0 {
		t.Fatalf("history has %d lines, want none", got)
	}
	s.resize(20, 24)
	requireScreen(t, s, 2, "one", "two", "$")
}

func TestShrinkMovesOnlyTheMissingRowsToHistory(t *testing.T) {
	s := newScreen(20, 8, 100)
	s.write([]byte(resizeTestLines(6)))
	s.resize(20, 4)
	requireScreen(t, s, 3, "line-2", "line-3", "line-4", "line-5")
	if got := strings.Join(s.historyLines(10), ","); got != "line-0,line-1" {
		t.Fatalf("history = %q", got)
	}
}

// xterm.js drops the rows below the cursor whether or not they hold text, so the model must show the same rows.
func TestShrinkDropsRowsBelowACursorThatMovedUp(t *testing.T) {
	s := newScreen(20, 6, 100)
	s.write([]byte(resizeTestLines(6) + "\x1b[2;1H"))
	s.resize(20, 3)
	requireScreen(t, s, 1, "line-0", "line-1", "line-2")
}

func TestShrinkMovesTheSavedCursorWithItsText(t *testing.T) {
	s := newScreen(20, 8, 100)
	s.write([]byte("a\r\nb\r\nc\r\nd\r\ne\x1b7\r\nf"))
	s.resize(20, 3)
	s.write([]byte("\x1b8!"))
	requireScreen(t, s, 1, "d", "e!", "f")
}

func TestShrinkOnTheAlternateScreen(t *testing.T) {
	s := newScreen(20, 10, 100)
	s.write([]byte("one\r\ntwo\r\n$ vim\x1b[?1049h" + "alt-0\r\nalt-1"))
	s.resize(20, 4)
	requireScreen(t, s, 1, "alt-0", "alt-1")
	s.write([]byte("\x1b[?1049l"))
	requireScreen(t, s, 2, "one", "two", "$ vim")
	if got := s.scrollbackLen(); got != 0 {
		t.Fatalf("history has %d lines, want none", got)
	}
}

// The hidden main screen loses rows at the top when its cursor is low: they belong to the history, and the cursor it gets
// back must still be on its own line.
func TestShrinkOfTheHiddenMainScreen(t *testing.T) {
	for _, mode := range []string{"1049", "1047"} {
		s := newScreen(20, 8, 100)
		s.write([]byte(resizeTestLines(6) + "\x1b[?" + mode + "h"))
		s.resize(20, 4)
		if mode == "1049" {
			s.write([]byte("\x1b[H"))
		}
		s.write([]byte("\x1b[?" + mode + "l"))
		requireScreen(t, s, 3, "line-2", "line-3", "line-4", "line-5")
		if got := strings.Join(s.historyLines(10), ","); got != "line-0,line-1" {
			t.Fatalf("mode %s: history = %q", mode, got)
		}
	}
}

// Each screen has its own saved cursor, so a resize cannot move one by the rows the other lost.
func TestSavedCursorOfEachScreenSurvivesResize(t *testing.T) {
	s := newScreen(20, 8, 100)
	s.write([]byte("a\r\nb\r\nc\x1b7\r\nd\x1b[?1049h" + resizeTestLines(8) + "\x1b7"))
	s.resize(20, 4)
	s.write([]byte("\x1b[H\x1b8!"))
	requireScreen(t, s, 3, "line-4", "line-5", "line-6", "line-7!")
	s.write([]byte("\x1b[?1049l\x1b8!"))
	requireScreen(t, s, 2, "a", "b", "c!", "d")
}

// A resize ends the scroll region, as in xterm.js. A region kept from the old height would scroll inside the first rows of
// a taller terminal and lose the lines instead of moving them to the history.
func TestResizeResetsTheScrollRegion(t *testing.T) {
	s := newScreen(20, 3, 100)
	s.resize(20, 6)
	s.write([]byte(resizeTestLines(6)))
	requireScreen(t, s, 5, "line-0", "line-1", "line-2", "line-3", "line-4", "line-5")

	s.write([]byte("\x1b[2;4r"))
	s.resize(20, 5)
	s.write([]byte("\x1b[H" + resizeTestLines(6)))
	if got := s.historyLines(1); len(got) != 1 || got[0] != "line-0" {
		t.Fatalf("history ends with %q, want line-0", got)
	}
}

func TestResizeToTheSameSizeKeepsTheScrollRegion(t *testing.T) {
	s := newScreen(20, 4, 100)
	s.write([]byte("\x1b[4;1Hstatus\x1b[1;3r"))
	s.resize(20, 4)
	s.write([]byte(resizeTestLines(5)))
	requireScreen(t, s, 2, "line-2", "line-3", "line-4", "status")
}
