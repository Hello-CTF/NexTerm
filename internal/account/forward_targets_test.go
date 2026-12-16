package account

import (
	"fmt"
	"testing"
)

func TestNormalizeForwardDeniedTargetsBoundsTheList(t *testing.T) {
	entries := make([]string, 0, maxForwardDeniedTargets+1)
	for i := range maxForwardDeniedTargets + 1 {
		entries = append(entries, fmt.Sprintf("34.%d.%d.1", i/256, i%256))
	}
	if _, err := NormalizeForwardDeniedTargets(entries[:maxForwardDeniedTargets]); err != nil {
		t.Fatalf("a full list: %v", err)
	}
	if _, err := NormalizeForwardDeniedTargets(entries); err == nil {
		t.Fatal("a list over the bound was accepted")
	}
}
