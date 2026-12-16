package kube

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// helmOrderedJSON writes a release with its members in the given order, the large field repeated size bytes.
func helmOrderedJSON(name string, revision, size int, largeFirst bool) []byte {
	head := fmt.Sprintf(`"name":%q,"namespace":"apps","version":%d,"info":{"status":"deployed","description":"Install complete","notes":"n"},"chart":{"metadata":{"name":"big","version":"1.0.0"},"templates":[{"name":"t","data":"%s"}],"values":{"a":"b"}}`,
		name, revision, strings.Repeat("T", 1024))
	large := `"manifest":"` + strings.Repeat("A", size) + `","config":{"x":[1,2,{"y":"z"}]}`
	if largeFirst {
		return []byte("{" + large + "," + head + "}")
	}
	return []byte("{" + head + "," + large + "}")
}

func TestHelmHeadDecodingReadsOnlyMetadata(t *testing.T) {
	for _, largeFirst := range []bool{false, true} {
		head, err := decodeHelmHead(helmEncodeBytes(t, helmOrderedJSON("web", 3, 1<<20, largeFirst)), nil)
		if err != nil || head.Info.Status != "deployed" || head.Info.Description != "Install complete" || head.Chart.Name != "big" || head.Chart.Version != "1.0.0" {
			t.Fatalf("largeFirst=%v head = %+v, %v", largeFirst, head, err)
		}
	}
	for name, text := range map[string]string{
		"not an object": `[1,2]`,
		"truncated":     `{"info":{"status":"dep`,
		"bad key":       `{info:1}`,
	} {
		if _, err := decodeHelmHead(helmEncodeBytes(t, []byte(text)), nil); ipcCode(err) == "" {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	deep := []byte(`{"config":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`)
	if _, err := decodeHelmHead(helmEncodeBytes(t, deep), nil); !errors.Is(err, errHelmTooDeep) {
		t.Fatalf("deep err = %v", err)
	}
	if head, err := decodeHelmHead(helmEncodeBytes(t, helmOrderedJSON("web", 1, helmMaxDecoded, true)), nil); !errors.Is(err, errHelmTooLarge) {
		t.Fatalf("oversized err = %v %+v", err, head)
	}
	huge := []byte(`{"chart":{"metadata":{"name":"` + strings.Repeat("n", helmMaxField) + `"}}}`)
	if _, err := decodeHelmHead(helmEncodeBytes(t, huge), nil); !errors.Is(err, errHelmField) {
		t.Fatalf("huge field err = %v", err)
	}
	// Escaped quotes and brackets inside skipped strings do not end them.
	tricky := []byte(`{"manifest":"a\"}]{[\\","n":null,"b":true,"c":-1.5e3,"info":{"status":"failed"},"chart":null}`)
	if head, err := decodeHelmHead(helmEncodeBytes(t, tricky), nil); err != nil || head.Info.Status != "failed" {
		t.Fatalf("tricky = %+v, %v", head, err)
	}
}

// TestHelmListingStaysWithinMemoryBudget plants many large releases. Listing reads only their heads: in Helm's
// member order it stops before the manifest, and where the manifest comes first the shared budget fails the rows
// past it instead of reading on.
func TestHelmListingStaysWithinMemoryBudget(t *testing.T) {
	const releases, size = 40, 24 << 20
	for _, largeFirst := range []bool{false, true} {
		fake := newFakeCluster(t)
		store := newHelmStore()
		for index := range releases {
			name := fmt.Sprintf("big-%02d", index)
			store.addSecret("apps", name, 1, "deployed", helmEncodeBytes(t, helmOrderedJSON(name, 1, size, largeFirst)))
		}
		fake.extra = store.serve
		service := NewService(newResolver(fake.asset()))
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		list, err := service.HelmReleases(context.Background(), "cluster-1", "")
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		// The releases decode to 960 MiB; the fake API server's own encoding accounts for most of what is counted.
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 96<<20 {
			t.Fatalf("largeFirst=%v listing %d releases of %d MiB allocated %d MiB", largeFirst, releases, size>>20, allocated>>20)
		}
		if len(list.Releases) != releases {
			t.Fatalf("rows = %d", len(list.Releases))
		}
		var failed int
		for _, row := range list.Releases {
			if row.Error != "" {
				failed++
				if !strings.Contains(row.Error, "too large to read at once") {
					t.Fatalf("row error = %q", row.Error)
				}
			} else if row.Chart != "big" || row.Status != "deployed" {
				t.Fatalf("row = %+v", row)
			}
		}
		if largeFirst && failed == 0 || !largeFirst && failed != 0 {
			t.Fatalf("largeFirst=%v failed rows = %d", largeFirst, failed)
		}
	}
}

func TestHelmRequestsReadBoundedObjects(t *testing.T) {
	fake, store := newHelmFixture(t)
	store.addSecret("apps", "huge", 1, "deployed", string(bytes.Repeat([]byte("A"), helmMaxObjectBytes)))
	service := NewService(newResolver(fake.asset()))
	list, err := service.HelmReleases(context.Background(), "cluster-1", "apps")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range list.Releases {
		if row.Name == "huge" && row.Error == "" {
			t.Fatalf("an oversized storage object was read: %+v", row)
		}
	}
}
