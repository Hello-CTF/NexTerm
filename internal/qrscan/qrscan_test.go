package qrscan

import (
	"context"
	"testing"
)

func TestNativeResultMapsEveryOutcome(t *testing.T) {
	for code, want := range []Result{
		{Kind: KindScanned, Text: "secret"},
		{Kind: KindCancelled},
		{Kind: KindBlocked},
		{Kind: KindRestricted},
		{Kind: KindNoCamera},
		{Kind: KindFailed},
		{Kind: KindFailed},
	} {
		// Only a scan carries text, whatever the native side passes.
		if got := nativeResult(code, "secret"); got != want {
			t.Errorf("code %d gave kind %q, want %q", code, got.Kind, want.Kind)
		}
	}
	if got := nativeResult(-1, "secret"); got != (Result{Kind: KindFailed}) {
		t.Errorf("an unknown code gave kind %q", got.Kind)
	}
	if got := nativeResult(0, ""); got != (Result{Kind: KindFailed}) {
		t.Errorf("an empty scan gave kind %q", got.Kind)
	}
}

func TestScanReturnsTheAnswerOfItsOwnView(t *testing.T) {
	var s *scanner
	var labels Labels
	s = &scanner{
		open: func(id int64, l Labels) {
			labels = l
			// The answer of an earlier view arrives late.
			s.finish(id-1, Result{Kind: KindScanned, Text: "old"})
			s.finish(id, Result{Kind: KindScanned, Text: "new"})
			s.finish(id, Result{Kind: KindCancelled})
		},
		close: func(int64) { t.Error("an answered scan was closed") },
	}
	for range 2 {
		if got := s.scan(context.Background(), Labels{Hint: "hint"}); got.Text != "new" {
			t.Fatalf("result kind = %q with the wrong text", got.Kind)
		}
	}
	if labels.Hint != "hint" {
		t.Fatalf("labels = %+v", labels)
	}
}

func TestScanClosesTheViewWhenTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var opened, closed int64
	s := &scanner{
		open:  func(id int64, _ Labels) { opened = id; cancel() },
		close: func(id int64) { closed = id },
	}
	if got := s.scan(ctx, Labels{}); got.Kind != KindCancelled {
		t.Fatalf("kind = %q", got.Kind)
	}
	if closed == 0 || closed != opened {
		t.Fatalf("opened %d, closed %d", opened, closed)
	}
}

func TestScanRefusesASecondScan(t *testing.T) {
	var s *scanner
	var second Result
	s = &scanner{open: func(id int64, _ Labels) {
		second = s.scan(context.Background(), Labels{})
		s.finish(id, Result{Kind: KindCancelled})
	}}
	if got := s.scan(context.Background(), Labels{}); got.Kind != KindCancelled {
		t.Fatalf("first kind = %q", got.Kind)
	}
	if second.Kind != KindFailed {
		t.Fatalf("second kind = %q", second.Kind)
	}
}
