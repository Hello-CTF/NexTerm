package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.json")
	var value struct {
		A int `json:"a"`
	}
	if found, err := ReadJSON(path, &value); found || err != nil {
		t.Fatalf("no file: %v, %v", found, err)
	}
	for text, good := range map[string]bool{`{"a":1}` + "\n": true, `{"a":1,"b":2}`: false, `{"a":1} {}`: false, `{"a":1}]`: false, ``: false} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if found, err := ReadJSON(path, &value); found != good || (err == nil) != good {
			t.Errorf("%q: %v, %v", text, found, err)
		}
	}
	if _, err := ReadJSON(t.TempDir(), &value); err == nil {
		t.Error("a directory was read")
	}
}
