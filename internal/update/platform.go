package update

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// manualInstallOnly reports a platform whose releases are checked like a desktop's but whose package the user
// downloads and installs: releases carry an Android APK for arm64.
func manualInstallOnly(goos, goarch string) bool {
	return goos == "android" && goarch == "arm64"
}

// externalChannel returns how a platform without in-app installation gets its updates: "app-store" for iOS and
// iPadOS (TestFlight or the App Store) and "release" for an
// Android build no release package exists for (see manualInstallOnly for the one that is checked).
func externalChannel(goos string) string {
	switch goos {
	case "ios":
		return "app-store"
	case "android":
		return "release"
	}
	return ""
}

func platformSupported(goos, goarch string) error {
	switch goos + "/" + goarch {
	case "windows/amd64", "windows/arm64", "darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64":
		return nil
	}
	return msg.Errorf("Platform %s/%s does not support in-app installation", goos, goarch)
}
