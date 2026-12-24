package update

import (
	"strings"

	"golang.org/x/mod/semver"
)

// tagVersion returns a version in the form of a release tag, with exactly one "v", as package semver reads it.
func tagVersion(value string) string {
	return "v" + strings.TrimPrefix(strings.TrimSpace(value), "v")
}

// prerelease returns the part after the hyphen, or "" when there is none or the version is unreadable.
func prerelease(value string) string {
	return strings.TrimPrefix(semver.Prerelease(tagVersion(value)), "-")
}

func compareVersions(left, right string) int {
	return semver.Compare(tagVersion(left), tagVersion(right))
}

// isNewerVersion never accepts an unreadable candidate, and accepts any release over an unreadable current version:
// semver sorts unreadable versions before all others.
func isNewerVersion(candidate, current string) bool {
	return compareVersions(candidate, current) > 0
}

// ReleaseChannel selects which releases the updater offers. Stable is the default everywhere.
type ReleaseChannel string

const (
	ChannelStable ReleaseChannel = "stable"
	ChannelRC     ReleaseChannel = "rc"
)

// ReleaseChannelSettingKey is the local-only Setting row holding the channel. It is deliberately outside every
// synced key family (prefs.user.*, ai and sync metadata), so the choice never leaves this machine.
const ReleaseChannelSettingKey = "update.releaseChannel"

// ParseReleaseChannel accepts exactly the two known channel names.
func ParseReleaseChannel(value string) (ReleaseChannel, bool) {
	switch ReleaseChannel(value) {
	case ChannelStable:
		return ChannelStable, true
	case ChannelRC:
		return ChannelRC, true
	}
	return "", false
}

// NormalizeReleaseChannel maps a missing or invalid stored value to stable.
func NormalizeReleaseChannel(value string) ReleaseChannel {
	channel, _ := ParseReleaseChannel(value)
	if channel == "" {
		return ChannelStable
	}
	return channel
}

// isRCPrerelease reports whether a prerelease suffix is exactly rc.N; any other prerelease form is ignored
// on every channel.
func isRCPrerelease(pre string) bool {
	number, ok := strings.CutPrefix(pre, "rc.")
	if !ok || number == "" || (len(number) > 1 && number[0] == '0') {
		return false
	}
	for _, r := range number {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// releaseVisibleOn reports whether a published release may be offered on the channel: stable releases are
// visible everywhere, rc.N prereleases only on the RC channel, every other prerelease form nowhere.
func releaseVisibleOn(release Release, channel ReleaseChannel) bool {
	if release.Draft {
		return false
	}
	if !semver.IsValid(tagVersion(release.version())) {
		return false
	}
	pre := prerelease(release.version())
	if pre == "" {
		return !release.Prerelease
	}
	return release.Prerelease && channel == ChannelRC && isRCPrerelease(pre)
}

// runningPrerelease reports whether the running build is a prerelease build (for example 1.4.0-rc.1).
func runningPrerelease(current string) bool {
	return prerelease(current) != ""
}
