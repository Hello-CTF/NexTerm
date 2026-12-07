package watches

import (
	"sync"
	"testing"
)

func TestRegexWrapperIsCompiledOncePerPatternAndSkip(t *testing.T) {
	first := regexWrapper(`ERR\d+`, 3, false)
	if again := regexWrapper(`ERR\d+`, 3, false); again != first {
		t.Fatal("the same wrapper was compiled twice")
	}
	if regexWrapper(`ERR\d+`, 4, false) == first || regexWrapper(`ERR\d+`, 3, true) == first {
		t.Fatal("wrappers with another skip or anchoring share a compiled regex")
	}
	// The skip counts runes before the match may start.
	if loc := first.FindStringSubmatchIndex("ERR1 ERR2"); loc == nil || loc[2] != 5 {
		t.Fatalf("match = %v; want the match at or after rune 3", loc)
	}
	if regexWrapper(`ERR\d+`, 0, true).MatchString("ERR1 x") {
		t.Fatal("the whole-input wrapper matched before the end")
	}

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for skip := range maxCachedRegexWrappers + 16 {
				if !regexWrapper(`x`, skip+worker, false).MatchString(string(make([]byte, skip+worker)) + "x") {
					t.Errorf("wrapper with skip %d did not match", skip+worker)
					return
				}
			}
		}()
	}
	wg.Wait()
	regexWrappers.mu.Lock()
	size := len(regexWrappers.entries)
	regexWrappers.mu.Unlock()
	if size > maxCachedRegexWrappers {
		t.Fatalf("cache holds %d wrappers; the bound is %d", size, maxCachedRegexWrappers)
	}
}
