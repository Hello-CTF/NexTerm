package msg

import (
	"errors"
	"io"
	"testing"
)

func TestMessagesKeepTheirText(t *testing.T) {
	if got := T("Disconnected"); got != "Disconnected" {
		t.Fatalf("T = %q", got)
	}
	if got := New("Permission denied").Error(); got != "Permission denied" {
		t.Fatalf("New = %q", got)
	}
	if got := Sprintf("Command %d did not run", 12); got != "Command 12 did not run" {
		t.Fatalf("Sprintf = %q", got)
	}
}

func TestErrorfWrapsTheCause(t *testing.T) {
	err := Errorf("Could not connect to %s: %w", "web-01", io.EOF)
	if err.Error() != "Could not connect to web-01: EOF" {
		t.Fatalf("Errorf = %q", err.Error())
	}
	if !errors.Is(err, io.EOF) {
		t.Fatal("Errorf does not wrap the cause")
	}
}
