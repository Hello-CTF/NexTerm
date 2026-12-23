package diagcapture

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"

	"github.com/google/pprof/profile"
)

func unpackProfile(t *testing.T, content string) string {
	t.Helper()
	in, err := gzip.NewReader(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := out.ReadFrom(in); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func privateProfile(t *testing.T) []byte {
	t.Helper()
	mapping := []*profile.Mapping{
		{ID: 1, Start: 1, Limit: 2, File: `C:\Users\bob\Apps\NexTerm.exe`, BuildID: `C:\Users\bob\Apps\NexTerm.exe2026-12-23 04:05:06.789 +0800 CST`},
		{ID: 2, Start: 3, Limit: 4, File: "/home/bob/lib/libx.so", BuildID: "0123456789abcdef"},
	}
	var functions []*profile.Function
	var locations []*profile.Location
	for i, file := range []string{"runtime/proc.go", "github.com/x/y@v1.2.3/z.go", "/home/bob/go/pkg/mod/github.com/x/w@v1.0.0/w.go", `C:\Users\bob\src\tab.go`} {
		id := uint64(i + 1)
		functions = append(functions, &profile.Function{ID: id, Name: "main.run", Filename: file})
		locations = append(locations, &profile.Location{ID: id, Address: 1, Mapping: mapping[i%2], Line: []profile.Line{{Function: functions[i], Line: 7}}})
	}
	p := &profile.Profile{
		DropFrames: "bob.*", KeepFrames: "bob", DocURL: "https://bob.example", Comments: []string{"made by bob"},
		SampleType: []*profile.ValueType{{Type: "cpu", Unit: "nanoseconds"}}, Mapping: mapping, Function: functions, Location: locations,
		Sample: []*profile.Sample{{Location: locations, Value: []int64{42}, Label: map[string][]string{"query": {"bob"}}}},
	}
	var out bytes.Buffer
	if err := p.Write(&out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestCleanProfileKeepsWhatAnAnalysisNeeds(t *testing.T) {
	raw := privateProfile(t)
	if !strings.Contains(unpackProfile(t, string(raw)), "bob") {
		t.Fatal("the test profile holds nothing private")
	}
	cleaned, err := cleanProfile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(unpackProfile(t, string(cleaned)), "bob") {
		t.Fatal("the profile still holds the account name")
	}
	p, err := profile.ParseData(cleaned)
	if err != nil {
		t.Fatal(err)
	}
	if p.Mapping[0].File != "NexTerm.exe" || p.Mapping[1].File != "libx.so" || p.Mapping[0].BuildID != "" || p.Mapping[1].BuildID != "0123456789abcdef" || p.Sample[0].Value[0] != 42 {
		t.Errorf("%+v", p.Mapping)
	}
	for i, want := range []string{"runtime/proc.go", "github.com/x/y@v1.2.3/z.go", "github.com/x/w@v1.0.0/w.go", "tab.go"} {
		if got := p.Function[i]; got.Filename != want || got.Name != "main.run" {
			t.Errorf("%+v, want %s", got, want)
		}
	}
	for _, broken := range [][]byte{nil, []byte("text"), raw[:len(raw)/2], append([]byte{0x1f, 0x8b}, "junk"...)} {
		if _, err := cleanProfile(broken); err == nil {
			t.Errorf("%.10q was accepted", broken)
		}
	}
}

func TestProfilesInAnArchiveNameNoFolders(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Dir(executable)
	var own bytes.Buffer
	if err := pprof.Lookup("heap").WriteTo(&own, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unpackProfile(t, own.String()), folder) {
		t.Skip("profiles do not name the executable on this system")
	}
	s, _ := startQuiet(t, nil)
	for name, content := range map[string][]byte{"cpu-first.pprof": privateProfile(t), "profiles/heap-0000-x.pprof": own.Bytes(), "profiles/block-0000-x.pprof": []byte("/home/bob")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(s.Dir(), name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.Dir(), name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, live := range []bool{true, false} {
		if !live {
			s.Stop()
		}
		packed, err := s.testPack(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		files := readArchive(t, packed.Path)
		profiles := 0
		for name, content := range files {
			if strings.HasSuffix(name, ".pprof") {
				profiles++
				if text := unpackProfile(t, content); strings.Contains(text, folder) || strings.Contains(text, "bob") {
					t.Errorf("%s names a folder", name)
				}
			}
		}
		if _, there := files["profiles/heap-packed.pprof"]; there != live || profiles < 3 {
			t.Errorf("live %t: %d profiles, live snapshot %t", live, profiles, there)
		}
		if _, there := files["profiles/block-0000-x.pprof"]; there || !strings.Contains(files[packedFile], "left_out_unreadable_profiles: 1") {
			t.Errorf("an unreadable profile: %s", files[packedFile])
		}
	}
}
