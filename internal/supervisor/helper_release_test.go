package supervisor

import (
	"testing"
)

func TestNewerThan(t *testing.T) {
	helper := func(version string, protocol int) RunningHelper {
		return RunningHelper{Protocol: protocol, Runtime: &RuntimeMetadata{Version: version}}
	}
	cases := []struct {
		name    string
		helper  RunningHelper
		local   string
		wantNew bool
	}{
		{"newer release", helper("1.4.1", ProtocolVersion), "1.4.0", true},
		{"v prefix", helper("v1.5.0", ProtocolVersion), "1.4.0", true},
		{"older release", helper("1.3.0", ProtocolVersion), "1.4.0", false},
		{"same version", helper("1.4.0", ProtocolVersion), "1.4.0", false},
		{"rc is older than stable", helper("1.4.0-rc.1", ProtocolVersion), "1.4.0", false},
		{"dev helper", helper("dev", ProtocolVersion), "1.4.0", false},
		{"dev local", helper("1.4.0", ProtocolVersion), "dev", false},
		{"other protocol", helper("9.0.0", ProtocolVersion-1), "1.4.0", false},
		{"no runtime", RunningHelper{Protocol: ProtocolVersion}, "1.4.0", false},
	}
	for _, tc := range cases {
		if got := tc.helper.NewerThan(RuntimeMetadata{Version: tc.local}); got != tc.wantNew {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestReleaseOlder(t *testing.T) {
	release := func(version, commit string) RuntimeMetadata { return RuntimeMetadata{Version: version, Commit: commit} }
	cases := []struct {
		name    string
		running RuntimeMetadata
		local   RuntimeMetadata
		want    bool
	}{
		{"older release", release("1.4.4", "aaa"), release("1.5.0", "bbb"), true},
		{"older rc of the same version", release("v1.5.0-rc.2", "aaa"), release("1.5.0", "bbb"), true},
		{"same version other commit", release("1.5.0", "aaa"), release("1.5.0", "bbb"), false},
		{"newer release", release("1.6.0", "aaa"), release("1.5.0", "bbb"), false},
		{"dev local", release("1.4.4", "aaa"), release("dev", "unknown"), false},
		{"placeholder local", release("1.4.4", "aaa"), release("0.0.0", "bbb"), false},
		{"dev helper", release("dev", "unknown"), release("1.5.0", "bbb"), false},
		{"dirty local", release("1.4.4", "aaa"), release("1.5.0", "bbb+dirty"), false},
		{"no helper commit", release("1.4.4", ""), release("1.5.0", "bbb"), false},
	}
	for _, tc := range cases {
		if got := ReleaseOlder(tc.running, tc.local); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestNewerHelperIsNotStaleAndNotReplaced(t *testing.T) {
	running := RunningHelper{
		Protocol: ProtocolVersion, ActivityKnown: true,
		Runtime: &RuntimeMetadata{Version: "2.0.0", SHA256: "aa"},
	}
	local := RuntimeMetadata{Version: "1.0.0", SHA256: "bb"}
	build := describeHelperBuild(running, local, StartEnv{})
	if build.Stale || !build.Newer || build.ConsentToken != "" || build.Notice() != "" {
		t.Fatalf("newer helper: %+v", build)
	}
	running.Runtime.Version = "0.9.0"
	build = describeHelperBuild(running, local, StartEnv{})
	if !build.Stale || build.Newer || build.StaleReason != "build" {
		t.Fatalf("older helper: %+v", build)
	}
}

func TestSameReleaseOfAnotherExecutableIsNotStale(t *testing.T) {
	helper := RunningHelper{Protocol: ProtocolVersion, ActivityKnown: true,
		Runtime: &RuntimeMetadata{Version: "1.4.0", Commit: "abc", SHA256: "aa"}}
	local := RuntimeMetadata{Version: "1.4.0", Commit: "abc", SHA256: "bb"}
	build := describeHelperBuild(helper, local, StartEnv{})
	if build.Stale || build.Newer || build.ConsentToken != "" {
		t.Fatalf("same release, other executable: %+v", build)
	}
	for name, other := range map[string]RuntimeMetadata{
		"other commit":  {Version: "1.4.0", Commit: "def", SHA256: "bb"},
		"other version": {Version: "1.5.0", Commit: "abc", SHA256: "bb"},
		"dev build":     {Version: "dev", Commit: "unknown", SHA256: "bb"},
		"dirty":         {Version: "1.4.0", Commit: "abc+dirty", SHA256: "bb"},
		"placeholder":   {Version: "0.0.0", Commit: "abc", SHA256: "bb"},
	} {
		if build := describeHelperBuild(helper, other, StartEnv{}); build.Newer == build.Stale && !build.Stale {
			t.Errorf("%s: %+v", name, build)
		}
	}
	devHelper := RunningHelper{Protocol: ProtocolVersion, Runtime: &RuntimeMetadata{Version: "dev", Commit: "unknown", SHA256: "aa"}}
	if !describeHelperBuild(devHelper, RuntimeMetadata{Version: "dev", Commit: "unknown", SHA256: "bb"}, StartEnv{}).Stale {
		t.Fatal("dev builds with different digests stay stale")
	}
}
