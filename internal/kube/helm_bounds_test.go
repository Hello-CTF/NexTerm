package kube

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// helmHeadJSON writes the members Helm puts first; the release without user values has no config, as Helm omits it.
func helmHeadJSON(name string, revision int) string {
	config := `,"config":{"x":[1,2,{"y":"z"}]}`
	if strings.HasSuffix(name, "-plain") {
		config = ""
	}
	return fmt.Sprintf(`"name":%q,"namespace":"apps","version":%d,"info":{"status":"deployed","description":"Install complete","notes":"n"},"chart":{"metadata":{"name":"big","version":"1.0.0"},"templates":[{"name":"t","data":"%s"}],"values":{"a":"b"}}%s`,
		name, revision, strings.Repeat("T", 1024), config)
}

// helmOrderedJSON writes a release in Helm's member order, or with the manifest of size bytes first.
func helmOrderedJSON(name string, revision, size int, largeFirst bool) []byte {
	head := helmHeadJSON(name, revision)
	large := `"manifest":"` + strings.Repeat("A", size) + `"`
	if largeFirst {
		return []byte("{" + large + "," + head + "}")
	}
	return []byte("{" + head + "," + large + "}")
}

// largeHelmReleases encodes releases whose manifests are size bytes each. The large part is compressed once and
// shared: a gzip stream may hold several members, which the reader joins.
func largeHelmReleases(t *testing.T, names []string, size int, largeFirst bool) []string {
	t.Helper()
	compress := func(text string) []byte {
		var buffer bytes.Buffer
		writer := gzip.NewWriter(&buffer)
		_, _ = writer.Write([]byte(text))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return buffer.Bytes()
	}
	large := compress(`"manifest":"` + strings.Repeat("A", size) + `"`)
	texts := make([]string, 0, len(names))
	for _, name := range names {
		var parts [][]byte
		if largeFirst {
			parts = [][]byte{compress("{"), large, compress("," + helmHeadJSON(name, 1) + "}")}
		} else {
			parts = [][]byte{compress("{" + helmHeadJSON(name, 1) + ","), large, compress("}")}
		}
		texts = append(texts, base64.StdEncoding.EncodeToString(bytes.Join(parts, nil)))
	}
	return texts
}

func TestHelmHeadDecodingReadsOnlyMetadata(t *testing.T) {
	for _, largeFirst := range []bool{false, true} {
		head, err := decodeHelmHead(helmEncodeBytes(t, helmOrderedJSON("web", 3, 1<<20, largeFirst)), helmMaxField)
		if err == nil {
			_, err = decodeHelmHead(helmEncodeBytes(t, helmOrderedJSON("web-plain", 3, 1<<20, largeFirst)), helmMaxField)
		}
		if err != nil || head.Info.Status != "deployed" || head.Info.Description != "Install complete" || head.Chart.Name != "big" || head.Chart.Version != "1.0.0" {
			t.Fatalf("largeFirst=%v head = %+v, %v", largeFirst, head, err)
		}
	}
	for name, text := range map[string]string{
		"not an object": `[1,2]`,
		"truncated":     `{"info":{"status":"dep`,
		"bad key":       `{info:1}`,
	} {
		if _, err := decodeHelmHead(helmEncodeBytes(t, []byte(text)), helmMaxField); ipcCode(err) == "" {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	deep := []byte(`{"config":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`)
	if _, err := decodeHelmHead(helmEncodeBytes(t, deep), helmMaxField); !errors.Is(err, errHelmTooDeep) {
		t.Fatalf("deep err = %v", err)
	}
	if head, err := decodeHelmHead(helmEncodeBytes(t, helmOrderedJSON("web", 1, helmMaxDecoded, true)), helmMaxField); !errors.Is(err, errHelmTooLarge) {
		t.Fatalf("oversized err = %v %+v", err, head)
	}
	huge := []byte(`{"chart":{"metadata":{"name":"` + strings.Repeat("n", helmMaxField) + `"}}}`)
	if _, err := decodeHelmHead(helmEncodeBytes(t, huge), helmMaxField); !errors.Is(err, errHelmField) {
		t.Fatalf("huge field err = %v", err)
	}
	// Escaped quotes and brackets inside skipped strings do not end them.
	tricky := []byte(`{"manifest":"a\"}]{[\\","n":null,"b":true,"c":-1.5e3,"info":{"status":"failed"},"chart":null}`)
	if head, err := decodeHelmHead(helmEncodeBytes(t, tricky), helmMaxField); err != nil || head.Info.Status != "failed" {
		t.Fatalf("tricky = %+v, %v", head, err)
	}
}

// TestHelmListingStaysWithinMemoryBudget plants many large releases. Listing keeps only their heads: in Helm's
// member order it stops before the manifest, and where the manifest comes first it is skipped without being kept.
func TestHelmListingStaysWithinMemoryBudget(t *testing.T) {
	const releases, size = 40, 24 << 20
	for _, largeFirst := range []bool{false, true} {
		fake := newFakeCluster(t)
		store := newHelmStore()
		names := make([]string, releases)
		for index := range names {
			names[index] = fmt.Sprintf("big-%02d", index)
			if index%2 == 0 {
				names[index] += "-plain"
			}
		}
		for index, text := range largeHelmReleases(t, names, size, largeFirst) {
			store.addSecret("apps", names[index], 1, "deployed", text)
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
		for _, row := range list.Releases {
			if row.Error != "" || row.Chart != "big" || row.Status != "deployed" {
				t.Fatalf("largeFirst=%v row = %+v", largeFirst, row)
			}
		}
	}
}

// TestHelmListingSkipsLargeChartTemplates lists releases whose chart templates, which Helm stores between the chart
// metadata and the values, are 10 MiB each: skipping them costs no budget, so every row lists.
func TestHelmListingSkipsLargeChartTemplates(t *testing.T) {
	const releases, size = 30, 10 << 20
	compress := func(text string) []byte {
		var buffer bytes.Buffer
		writer := gzip.NewWriter(&buffer)
		_, _ = writer.Write([]byte(text))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return buffer.Bytes()
	}
	templates := compress(strings.Repeat("A", size))
	fake := newFakeCluster(t)
	store := newHelmStore()
	for index := range releases {
		name := fmt.Sprintf("tpl-%02d", index)
		head := fmt.Sprintf(`{"name":%q,"info":{"status":"deployed","description":"failed: TOPSECRETXY"},"chart":{"metadata":{"name":"big","version":"1.0.0"},"templates":[{"name":"t","data":"`, name)
		tail := `"}]},"config":{"auth":{"rootPassword":"TOPSECRETXY"}},"manifest":"m"}`
		text := base64.StdEncoding.EncodeToString(bytes.Join([][]byte{compress(head), templates, compress(tail)}, nil))
		store.addSecret("apps", name, 1, "deployed", text)
	}
	fake.extra = store.serve
	service := NewService(newResolver(fake.asset()))
	list, err := service.HelmReleases(context.Background(), "cluster-1", "apps")
	if err != nil || len(list.Releases) != releases {
		t.Fatalf("list = %d rows, %v", len(list.Releases), err)
	}
	for _, row := range list.Releases {
		if row.Error != "" || row.Chart != "big" || row.Description != "failed: <redacted>" {
			t.Fatalf("row = %+v", row)
		}
	}
}

// Values larger than a row's share leave the row readable; the description keeps only the pattern scrub.
func TestHelmHeadAllowanceIsPerRow(t *testing.T) {
	if helmRowAllowance(1) != helmMaxField || helmRowAllowance(10_000) != helmRowMin || helmRowAllowance(256) != helmRequestBudget/256 {
		t.Fatalf("allowances = %d, %d, %d", helmRowAllowance(1), helmRowAllowance(10_000), helmRowAllowance(256))
	}
	release := `{"info":{"status":"failed","description":"failed: password=TOPSECRETZZ and TOPSECRETYY"},"chart":{"metadata":{"name":"c"}},"config":{"blob":"` +
		strings.Repeat("x", 2*helmRowMin) + `","token":"TOPSECRETYY"}}`
	small, err := decodeHelmHead(helmEncodeBytes(t, []byte(release)), helmRowMin)
	if err != nil || small.Info.Description != "failed: password=<redacted> and TOPSECRETYY" {
		t.Fatalf("small allowance = %+v, %v", small.Info, err)
	}
	large, err := decodeHelmHead(helmEncodeBytes(t, []byte(release)), helmMaxField)
	if err != nil || large.Info.Description != "failed: password=<redacted> and <redacted>" {
		t.Fatalf("large allowance = %+v, %v", large.Info, err)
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
