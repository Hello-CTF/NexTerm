package helperbundle

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testHelpers(seed string) map[string][]byte {
	helpers := map[string][]byte{}
	for _, name := range Names() {
		helpers[name] = bytes.Repeat([]byte(seed+" "+name+"\n"), 5000)
	}
	return helpers
}

func testBundle(t *testing.T, seed string) string {
	t.Helper()
	var out strings.Builder
	if err := Write(&out, "1.2.3", "commit-"+seed, testHelpers(seed)); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// flipPayload damages one byte near the end of the compressed helpers.
func flipPayload(data string) string {
	damaged := []byte(data)
	damaged[len(damaged)-20] ^= 0xff
	return string(damaged)
}

func TestWriteIsReproducibleAndRequiresEveryHelper(t *testing.T) {
	if testBundle(t, "a") != testBundle(t, "a") {
		t.Fatal("the same helpers produced different bundles")
	}
	helpers := testHelpers("a")
	delete(helpers, "nexterm-helper-linux-arm64")
	if err := Write(&strings.Builder{}, "1.2.3", "c", helpers); err == nil {
		t.Fatal("a bundle without the linux-arm64 helper was accepted")
	}
	helpers = testHelpers("a")
	helpers["nexterm-helper-plan9-amd64"] = []byte("x")
	if err := Write(&strings.Builder{}, "1.2.3", "c", helpers); err == nil {
		t.Fatal("an unknown helper was accepted")
	}
}

func TestFindLocatesTheBundleInABinary(t *testing.T) {
	data := testBundle(t, "a")
	// The binary also carries the header's text as a pattern, which is not a bundle.
	prefix := "code NEXTERM-HELPER-BUNDLE/1 (\\d{10}) (\\d{10})\n code "
	bundle, err := Find([]byte(prefix + data + "more code"))
	if err != nil {
		t.Fatal(err)
	}
	if err := bundle.Verify(); err != nil {
		t.Fatal(err)
	}
	if bundle.Index.Version != "1.2.3" || bundle.Index.Commit != "commit-a" {
		t.Fatalf("index = %+v", bundle.Index)
	}
	if _, err := Find([]byte(prefix)); !errors.Is(err, ErrMissing) {
		t.Fatalf("binary without a bundle: %v", err)
	}
	for name, binary := range map[string]string{"two bundles": data + data, "truncated": data[:len(data)-1]} {
		if _, err := Find([]byte(binary)); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
	damaged, err := Find([]byte(flipPayload(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := damaged.Verify(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("damaged payload: %v", err)
	}
}

func TestStoreUnpacksOnlyTheRequestedHelperPrivately(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bundled")
	store := NewStore(testBundle(t, "a"), dir)
	name := "nexterm-helper-linux-arm64"
	path, sha256, err := store.Helper(name)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := testHelpers("a")[name]; !bytes.Equal(content, want) || sha256 != digest(want) {
		t.Fatal("unpacked content or digest differs from the bundled helper")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600: a helper must not be executable on the device", info.Mode())
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unpacked %d files, %v; want only the requested helper", len(entries), err)
	}
	if _, _, err := store.Helper("nexterm-helper-plan9-amd64"); !errors.Is(err, ErrNotIncluded) {
		t.Fatalf("unknown helper: %v", err)
	}
}

func TestStoreRepairsAChangedFile(t *testing.T) {
	store := NewStore(testBundle(t, "a"), t.TempDir())
	name := "nexterm-helper-darwin-amd64"
	path, _, err := store.Helper(name)
	if err != nil {
		t.Fatal(err)
	}
	want := testHelpers("a")[name]
	changed := bytes.Clone(want)
	changed[0] ^= 0xff
	for label, content := range map[string][]byte{"same size": changed, "truncated": want[:10]} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.Helper(name); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
			t.Fatalf("%s: the changed file was not replaced", label)
		}
	}
}

func TestStoreRejectsMissingAndDamagedBundles(t *testing.T) {
	data := testBundle(t, "a")
	last := Names()[len(Names())-1]
	for name, test := range map[string]struct {
		data string
		want error
	}{
		"missing":      {"", ErrMissing},
		"no header":    {"garbage", ErrCorrupt},
		"truncated":    {data[:len(data)/2], ErrCorrupt},
		"payload":      {flipPayload(data), ErrCorrupt},
		"wrong digest": {strings.Replace(data, digest(testHelpers("a")[last]), strings.Repeat("0", 64), 1), ErrCorrupt},
	} {
		dir := filepath.Join(t.TempDir(), "bundled")
		if _, _, err := NewStore(test.data, dir).Helper(last); !errors.Is(err, test.want) {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "*", "*")); len(files) != 0 {
			t.Errorf("%s: left %v", name, files)
		}
	}
}

func TestStoreRemovesWhatEarlierVersionsUnpacked(t *testing.T) {
	dir := t.TempDir()
	name := "nexterm-helper-linux-amd64"
	old, _, err := NewStore(testBundle(t, "old"), dir).Helper(name)
	if err != nil {
		t.Fatal(err)
	}
	current, _, err := NewStore(testBundle(t, "new"), dir).Helper(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the earlier version's helper is still there: %v", err)
	}
	if content, _ := os.ReadFile(current); !bytes.Equal(content, testHelpers("new")[name]) {
		t.Fatal("the current helper is not the new one")
	}
}

func TestStoreConcurrentUse(t *testing.T) {
	store := NewStore(testBundle(t, "a"), t.TempDir())
	var group sync.WaitGroup
	for range 4 {
		for _, name := range Names() {
			group.Go(func() {
				path, sha256, err := store.Helper(name)
				if err != nil {
					t.Error(err)
					return
				}
				if content, err := os.ReadFile(path); err != nil || digest(content) != sha256 {
					t.Errorf("%s: incomplete content, %v", name, err)
				}
			})
		}
	}
	group.Wait()
}

// It also keeps Embedded referenced, so the linker leaves it in the binary the next test builds.
func TestEmbeddedMatchesTheBuild(t *testing.T) {
	if _, err := Parse(Embedded); err != nil && !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}

// The tag is set only by the mobile builds, so this compiles its file with a staged bundle on every host.
func TestTaggedBuildEmbedsTheStagedBundle(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH")
	}
	dir := t.TempDir()
	staged := filepath.Join(dir, "helpers.bundle")
	if err := os.WriteFile(staged, []byte(testBundle(t, "a")), 0o600); err != nil {
		t.Fatal(err)
	}
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	mapping := `{"Replace":{"` + filepath.ToSlash(filepath.Join(working, "helpers.bundle")) + `":"` + filepath.ToSlash(staged) + `"}}`
	if err := os.WriteFile(overlay, []byte(mapping), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "embedded.test")
	command := exec.Command(goTool, "test", "-c", "-tags", "helperbundle", "-overlay", overlay, "-o", binary, ".")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	content, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := Find(content)
	if err != nil {
		t.Fatal(err)
	}
	if err := bundle.Verify(); err != nil {
		t.Fatal(err)
	}
}
