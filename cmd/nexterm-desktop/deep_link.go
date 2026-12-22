package main

import (
	"strings"
	"sync"
)

const deepLinkScheme = "nexterm://"

const deepLinkEvent = "app://deep-link"

// Any web page or app can send a link, so its size and the number that waits for the interface are bounded. Real
// links are far shorter.
const (
	maxDeepLinkLength   = 2048
	maxPendingDeepLinks = 8
)

// nativeLinks holds the links the iOS shell hands over, which can arrive before the service exists (deep_link_ios.go).
var nativeLinks deepLinkRelay

func extractDeepLink(args []string) ([]string, string) {
	for i, arg := range args {
		if strings.HasPrefix(arg, deepLinkScheme) {
			cleaned := make([]string, 0, len(args)-1)
			cleaned = append(cleaned, args[:i]...)
			cleaned = append(cleaned, args[i+1:]...)
			return cleaned, arg
		}
	}
	return args, ""
}

func findDeepLink(args []string) string {
	for _, arg := range args {
		if strings.HasPrefix(arg, deepLinkScheme) {
			return arg
		}
	}
	return ""
}

type deepLinkRelay struct {
	mu      sync.Mutex
	ready   bool
	pending []string
	emit    func(url string)
}

func (r *deepLinkRelay) onEmit(emit func(url string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emit = emit
}

// forwardTo hands every link, those already waiting first, to next.
func (r *deepLinkRelay) forwardTo(next *deepLinkRelay) {
	r.onEmit(next.deliver)
	for _, url := range r.consume() {
		next.deliver(url)
	}
}

func (r *deepLinkRelay) deliver(url string) {
	if len(url) > maxDeepLinkLength {
		// The interface reports the bare scheme as an unrecognized link, so the user sees that something was refused.
		url = deepLinkScheme
	}
	r.mu.Lock()
	if !r.ready {
		if len(r.pending) < maxPendingDeepLinks {
			r.pending = append(r.pending, url)
		}
		r.mu.Unlock()
		return
	}
	emit := r.emit
	r.mu.Unlock()
	if emit != nil {
		emit(url)
	}
}

func (r *deepLinkRelay) consume() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ready = true
	links := r.pending
	r.pending = nil
	return links
}
