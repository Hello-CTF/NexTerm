// Package qrscan scans one QR code with the camera of an iPhone or iPad in a native full-screen view. Android has its
// own scanner in the app shell (build/android QrScanner.java), which answers the page directly; desktop systems and the
// server have none. The scanned text may be a one-time secret: it goes to the caller only and must never be logged.
package qrscan

import (
	"context"
	"sync"
)

// Kind tells how a scan ended; src/features/qr/qrScan.ts reads these values.
type Kind string

const (
	KindScanned    Kind = "scanned"
	KindCancelled  Kind = "cancelled"
	KindBlocked    Kind = "permission-blocked"
	KindRestricted Kind = "permission-restricted"
	KindNoCamera   Kind = "no-camera"
	KindFailed     Kind = "failed"
	// KindUnsupported is the only answer of a platform without a scanner.
	KindUnsupported Kind = "unsupported"
)

type Result struct {
	Kind Kind `json:"kind"`
	// Text is set for KindScanned only.
	Text string `json:"text,omitempty"`
}

// Labels are the texts of the native view, in the language of the interface.
type Labels struct {
	Hint        string `json:"hint"`
	Cancel      string `json:"cancel"`
	Unavailable string `json:"unavailable"`
}

// The outcomes qrscan_ios.m reports, in the order of its enum.
var nativeKinds = []Kind{KindScanned, KindCancelled, KindBlocked, KindRestricted, KindNoCamera, KindFailed}

func nativeResult(code int, text string) Result {
	if code < 0 || code >= len(nativeKinds) {
		return Result{Kind: KindFailed}
	}
	kind := nativeKinds[code]
	if kind != KindScanned {
		return Result{Kind: kind}
	}
	if text == "" {
		return Result{Kind: KindFailed}
	}
	return Result{Kind: KindScanned, Text: text}
}

// scanner runs one scan at a time and matches the answers of the native view, which arrive on another thread, to it.
type scanner struct {
	// open shows the view and returns at once; close removes it. Both take the id of the scan.
	open  func(id int64, labels Labels)
	close func(id int64)

	mu     sync.Mutex
	last   int64
	active int64
	result chan Result
}

func (s *scanner) scan(ctx context.Context, labels Labels) Result {
	s.mu.Lock()
	if s.active != 0 {
		s.mu.Unlock()
		return Result{Kind: KindFailed}
	}
	s.last++
	id, result := s.last, make(chan Result, 1)
	s.active, s.result = id, result
	s.mu.Unlock()

	s.open(id, labels)
	select {
	case r := <-result:
		return r
	case <-ctx.Done():
		// The page that asked is gone: nobody is left to receive the text.
		s.finish(id, Result{Kind: KindCancelled})
		s.close(id)
		return Result{Kind: KindCancelled}
	}
}

// finish ends the scan with this id; a late answer of an earlier one is dropped.
func (s *scanner) finish(id int64, result Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != id {
		return
	}
	s.active = 0
	s.result <- result
}
