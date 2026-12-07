package watches

import (
	"regexp"
	"strconv"
	"sync"
)

// maxCachedRegexWrappers bounds the compiled anchor wrappers kept; the cache
// starts over when it is full.
const maxCachedRegexWrappers = 512

type regexWrapperKey struct {
	pattern string
	skip    int
	// whole anchors the wrapper at the end of the input too.
	whole bool
}

// regexWrappers caches the anchored regexes condition evaluation and the
// live-suffix scan build for every observed chunk, keyed by pattern and the
// rune count they skip.
var regexWrappers = struct {
	mu      sync.Mutex
	entries map[regexWrapperKey]*regexp.Regexp
}{entries: make(map[regexWrapperKey]*regexp.Regexp)}

// regexWrapper returns `^(?:[\s\S]{skip,}?)(pattern)`, followed by `$` when
// whole is set. It panics like regexp.MustCompile on an invalid pattern.
func regexWrapper(pattern string, skip int, whole bool) *regexp.Regexp {
	key := regexWrapperKey{pattern: pattern, skip: skip, whole: whole}
	regexWrappers.mu.Lock()
	compiled, ok := regexWrappers.entries[key]
	regexWrappers.mu.Unlock()
	if ok {
		return compiled
	}
	source := "^(?:[\\s\\S]{" + strconv.Itoa(skip) + ",}?)(" + pattern + ")"
	if whole {
		source += "$"
	}
	compiled = regexp.MustCompile(source)
	regexWrappers.mu.Lock()
	if len(regexWrappers.entries) >= maxCachedRegexWrappers {
		clear(regexWrappers.entries)
	}
	regexWrappers.entries[key] = compiled
	regexWrappers.mu.Unlock()
	return compiled
}
