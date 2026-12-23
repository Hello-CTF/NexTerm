package main

import "testing"

// The numbers mirror androidVersionCode in scripts/lib/semver.mjs.
func TestExpectedAndroidVersionCode(t *testing.T) {
	for version, want := range map[string]int64{
		"2.0.1-rc.3": 200000103, "2.1.0-rc.0": 200100000, "2.1.0-rc.1": 200100001, "2.1.0-rc.98": 200100098, "2.1.0": 200100099,
	} {
		if got, err := expectedAndroidVersionCode(version); err != nil || got != want {
			t.Errorf("%s = %d, %v; want %d", version, got, err, want)
		}
	}
	for _, version := range []string{"2.1.0-rc.99", "2.1.0-rc.00", "2.1.0-beta.1", "0.0.0", "21.0.0"} {
		if got, err := expectedAndroidVersionCode(version); err == nil {
			t.Errorf("%s gave %d", version, got)
		}
	}
}
