package sync

import (
	"fmt"
	"testing"
	"time"
)

func TestTranscriptCacheBoundsAndClear(t *testing.T) {
	e := &Engine{transcriptCache: map[string]transcriptCacheEntry{}}
	// Entry count bound (128).
	for i := range transcriptCacheMaxEntries + 20 {
		id := fmt.Sprintf("owner\x00t-%d", i)
		payload := []byte("small")
		e.putTranscriptCache(id, transcriptCacheEntry{
			key:         transcriptCacheKey{id: id},
			payload:     payload,
			payloadHash: objectPayloadHash(payload),
		})
	}
	e.transcriptCacheMu.RLock()
	gotEntries := len(e.transcriptCache)
	_, hasOldest := e.transcriptCache["owner\x00t-0"]
	_, hasNewest := e.transcriptCache[fmt.Sprintf("owner\x00t-%d", transcriptCacheMaxEntries+19)]
	e.transcriptCacheMu.RUnlock()
	if gotEntries != transcriptCacheMaxEntries {
		t.Fatalf("entries = %d; want %d", gotEntries, transcriptCacheMaxEntries)
	}
	if hasOldest || !hasNewest {
		t.Fatalf("eviction order wrong: hasOldest=%v hasNewest=%v", hasOldest, hasNewest)
	}

	// Byte budget bound (16 MiB): insert 5 x 4 MiB -> at most 4 fit.
	e.clearTranscriptCache()
	chunk := make([]byte, 4<<20)
	for i := range 5 {
		id := fmt.Sprintf("owner\x00big-%d", i)
		e.putTranscriptCache(id, transcriptCacheEntry{key: transcriptCacheKey{id: id}, payload: chunk})
	}
	e.transcriptCacheMu.RLock()
	gotBytes := e.transcriptCacheBytes
	gotBigEntries := len(e.transcriptCache)
	e.transcriptCacheMu.RUnlock()
	if gotBytes > transcriptCacheMaxBytes || gotBigEntries != 4 {
		t.Fatalf("byte budget violated: bytes=%d entries=%d", gotBytes, gotBigEntries)
	}

	// Oversized payload (>16 MiB) is not cached and does not evict existing entries.
	huge := make([]byte, transcriptCacheMaxBytes+1)
	e.putTranscriptCache("owner\x00huge", transcriptCacheEntry{key: transcriptCacheKey{id: "huge"}, payload: huge})
	e.transcriptCacheMu.RLock()
	_, hasHuge := e.transcriptCache["owner\x00huge"]
	afterHuge := len(e.transcriptCache)
	e.transcriptCacheMu.RUnlock()
	if hasHuge || afterHuge != 4 {
		t.Fatalf("oversized entry altered cache: hasHuge=%v entries=%d", hasHuge, afterHuge)
	}

	// Clear resets everything.
	e.clearTranscriptCache()
	e.transcriptCacheMu.RLock()
	clearedEntries := len(e.transcriptCache)
	clearedBytes := e.transcriptCacheBytes
	e.transcriptCacheMu.RUnlock()
	if clearedEntries != 0 || clearedBytes != 0 {
		t.Fatalf("clearTranscriptCache left entries=%d bytes=%d", clearedEntries, clearedBytes)
	}
}

func TestRemoteDevicesCacheInvalidation(t *testing.T) {
	var c remoteDevicesCache
	c.devices = &RemoteFleetDevices{}
	c.at = time.Now()
	genBefore := c.gen
	c.invalidate()
	if c.devices != nil || !c.at.IsZero() || c.gen != genBefore+1 {
		t.Fatalf("invalidate did not reset cache: devices=%v at=%v gen=%d", c.devices, c.at, c.gen)
	}
}
