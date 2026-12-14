//go:build !windows

package installer

import (
	"strings"
	"testing"
)

// failures lists the attempts of a path check: a direct run, and a retry after
// the env step was interrupted.
var failures = []string{"", "env"}

// seedWorkingDirUnit makes the root look like an installed older release whose
// server unit was edited to run in a custom working directory.
func seedWorkingDirUnit(t *testing.T, s *sandbox, wd string) {
	t.Helper()
	s.seedLegacyBinary()
	shipped := systemdSource(t, "nexterm-server.service")
	unit := strings.Replace(shipped, "WorkingDirectory=/var/lib/nexterm", "WorkingDirectory="+wd, 1)
	if unit == shipped {
		t.Fatal("shipped unit has no WorkingDirectory=/var/lib/nexterm")
	}
	s.write("etc/systemd/system/nexterm-server.service", unit)
}

func runWithFailure(t *testing.T, s *sandbox, payload, failure string) runResult {
	t.Helper()
	if failure != "" {
		s.mustFail(payload, installOptions{failAt: failure})
	}
	return s.install(payload, installOptions{})
}

func TestSystemdMissingAndEmptyDataDirPreserveFallback(t *testing.T) {
	seedFallback := func(s *sandbox, dir, key string) {
		s.seedLegacyBinary()
		s.write(dir+"/data.db", "db-bytes\n")
		s.write(dir+"/master.key", key)
	}
	t.Run("no env", func(t *testing.T) {
		s := newSandbox(t, stubOptions{})
		seedFallback(s, "var/lib/nexterm/data", "fallback-key\n")
		s.mustInstall(s.payload("v2"), installOptions{})
		values := s.envValues("etc/nexterm/nexterm.env")
		expectValue(t, values, "NEXTERM_DATA_DIR", "/var/lib/nexterm/data")
		expectValue(t, values, "NEXTERM_MASTER_KEY_FILE", "/var/lib/nexterm/data/master.key")
		expect(t, s.read("var/lib/nexterm/data/master.key") == "fallback-key\n" && s.read("var/lib/nexterm/data/data.db") == "db-bytes\n", "fallback data changed")
		expect(t, !s.exists("etc/nexterm/master.key") && len(s.opensslCalls()) == 0, "no new key may be generated")
	})
	t.Run("explicit empty", func(t *testing.T) {
		s := newSandbox(t, stubOptions{})
		seedFallback(s, "var/lib/nexterm/data", "fallback-key\n")
		s.write("etc/nexterm/nexterm.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_DB=sqlite\n")
		s.mustInstall(s.payload("v2"), installOptions{})
		values := s.envValues("etc/nexterm/nexterm.env")
		expectValue(t, values, "NEXTERM_DATA_DIR", "")
		expectValue(t, values, "NEXTERM_MASTER_KEY_FILE", "/var/lib/nexterm/data/master.key")
		expect(t, s.read("var/lib/nexterm/data/master.key") == "fallback-key\n" && !s.exists("etc/nexterm/master.key"), "fallback key not adopted")
	})
	t.Run("custom working directory", func(t *testing.T) {
		s := newSandbox(t, stubOptions{})
		seedWorkingDirUnit(t, s, "/srv/wd")
		s.write("srv/wd/data/master.key", "custom-wd-key\n")
		s.mustInstall(s.payload("v2"), installOptions{})
		values := s.envValues("etc/nexterm/nexterm.env")
		expectValue(t, values, "NEXTERM_DATA_DIR", "/srv/wd/data")
		expectValue(t, values, "NEXTERM_MASTER_KEY_FILE", "/srv/wd/data/master.key")
		expect(t, s.read("srv/wd/data/master.key") == "custom-wd-key\n", "key changed")
	})
}

func TestSystemdRelativeDataDirResolvedAgainstWorkingDir(t *testing.T) {
	t.Run("unchanged working directory", func(t *testing.T) {
		s := newSandbox(t, stubOptions{})
		s.seedFirstInstall()
		s.remove("etc/nexterm/master.key")
		s.write("var/lib/nexterm/data/master.key", "relative-key\n")
		s.write("etc/nexterm/nexterm.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=data\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_DB=sqlite\n")
		s.write("etc/nexterm/onlyserver.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=data\nNEXTERM_DB=sqlite\n")
		s.mustInstall(s.payload("v2"), installOptions{})
		values := s.envValues("etc/nexterm/nexterm.env")
		expectValue(t, values, "NEXTERM_DATA_DIR", "data")
		expectValue(t, values, "NEXTERM_MASTER_KEY_FILE", "/var/lib/nexterm/data/master.key")
		expect(t, s.read("var/lib/nexterm/data/master.key") == "relative-key\n" && !s.exists("etc/nexterm/master.key"), "relative key not adopted")
	})
	t.Run("custom working directory", func(t *testing.T) {
		s := newSandbox(t, stubOptions{})
		seedWorkingDirUnit(t, s, "/srv/wd")
		s.write("etc/nexterm/nexterm.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=rel-data\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_DB=sqlite\n")
		s.write("srv/wd/rel-data/master.key", "relative-custom-wd-key\n")
		got := s.mustInstall(s.payload("v2"), installOptions{})
		expect(t, strings.Contains(got.stdout, "absolutized relative NEXTERM_DATA_DIR"), "stdout: %s", got.stdout)
		values := s.envValues("etc/nexterm/nexterm.env")
		expectValue(t, values, "NEXTERM_DATA_DIR", "/srv/wd/rel-data")
		expectValue(t, values, "NEXTERM_MASTER_KEY_FILE", "/srv/wd/rel-data/master.key")
		expect(t, s.read("srv/wd/rel-data/master.key") == "relative-custom-wd-key\n", "key changed")
	})
}

func TestSystemdUpgradePreservesRelativeServicePaths(t *testing.T) {
	s := newSandbox(t, stubOptions{})
	s.seedFirstInstall()
	for index, name := range []string{"nexterm", "onlyserver"} {
		unit := "etc/systemd/system/" + serverUnits[index]
		s.write(unit, strings.Replace(s.read(unit), "WorkingDirectory=/var/lib/nexterm", "WorkingDirectory=/srv/old-wd", 1))
		s.write("etc/nexterm/"+name+".env", "NEXTERM_DB=postgres\nNEXTERM_DATA_DIR=/var/lib/nexterm\nNEXTERM_WEB_ROOT=web assets\nNEXTERM_DB_PASSWORD_FILE=secrets/../db-password\nNEXTERM_MASTER_KEY_FILE=/etc/nexterm/master.key\n")
	}
	payload := s.payload("v2")
	s.mustFail(payload, installOptions{failAt: "masterkey"})
	s.mustInstall(payload, installOptions{})
	for index, name := range []string{"nexterm", "onlyserver"} {
		values := s.envValues("etc/nexterm/" + name + ".env")
		expectValue(t, values, "NEXTERM_WEB_ROOT", "/srv/old-wd/web assets")
		expectValue(t, values, "NEXTERM_DB_PASSWORD_FILE", "/srv/old-wd/db-password")
		expect(t, strings.Contains(s.read("etc/systemd/system/"+serverUnits[index]), "WorkingDirectory=/var/lib/nexterm"), "unit not replaced")
	}
}

func TestSystemdPathNormalizationAndContainment(t *testing.T) {
	seedDotDot := func(s *sandbox) {
		s.seedFirstInstall()
		s.remove("etc/nexterm/master.key")
		s.write("srv/nexterm-data/master.key", "dotdot-key\n")
		s.write("etc/nexterm/nexterm.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/srv/missing/../nexterm-data\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_DB=sqlite\n")
		s.write("etc/nexterm/onlyserver.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/srv/missing/../nexterm-data\nNEXTERM_DB=sqlite\n")
	}
	for _, failure := range []string{"", "masterkey"} {
		t.Run("dotdot fail="+failure, func(t *testing.T) {
			s := newSandbox(t, stubOptions{})
			seedDotDot(s)
			payload := s.payload("v2")
			if failure != "" {
				s.mustFail(payload, installOptions{failAt: failure})
			}
			s.mustInstall(payload, installOptions{})
			expectValue(t, s.envValues("etc/nexterm/nexterm.env"), "NEXTERM_MASTER_KEY_FILE", "/srv/nexterm-data/master.key")
			expect(t, s.read("srv/nexterm-data/master.key") == "dotdot-key\n" && !s.exists("etc/nexterm/master.key"), "cleaned key path not adopted")
		})
	}
	t.Run("containment", func(t *testing.T) {
		s := newSandbox(t, stubOptions{})
		s.seedFirstInstall()
		s.remove("etc/nexterm/master.key")
		s.write("review-escaped/master.key", "contained-key\n")
		s.write("etc/nexterm/nexterm.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/var/lib/nexterm\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_MASTER_KEY_FILE=/../review-escaped/master.key\nNEXTERM_DB=sqlite\n")
		s.write("etc/nexterm/onlyserver.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/var/lib/nexterm\nNEXTERM_DB=sqlite\n")
		s.mustInstall(s.payload("v2"), installOptions{})
		expect(t, s.read("review-escaped/master.key") == "contained-key\n", "the escaped path must resolve inside the staged root")
		expect(t, !s.baseExists("review-escaped"), "the staged root's parent must never be touched")
		// The admin's raw value is preserved; systemd cleans it identically.
		expectValue(t, s.envValues("etc/nexterm/nexterm.env"), "NEXTERM_MASTER_KEY_FILE", "/../review-escaped/master.key")
	})
}

func TestSystemdEnvCommentContinuationKeepsAssignment(t *testing.T) {
	for _, failure := range failures {
		t.Run("fail="+failure, func(t *testing.T) {
			s := newSandbox(t, stubOptions{})
			s.seedFirstInstall()
			s.remove("etc/nexterm/master.key")
			s.write("srv/comment-data/master.key", "comment-key\n")
			s.write("etc/nexterm/nexterm.env", "# continuation comment \\\nNEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/srv/comment-data\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_DB=sqlite\n")
			s.write("etc/nexterm/onlyserver.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/srv/comment-data\nNEXTERM_DB=sqlite\n")
			got := runWithFailure(t, s, s.payload("v2"), failure)
			expect(t, got.code == 0, "stderr: %s", got.stderr)
			// An assignment after a comment-ending backslash stays active.
			expectValue(t, s.envValues("etc/nexterm/nexterm.env"), "NEXTERM_MASTER_KEY_FILE", "/srv/comment-data/master.key")
			expect(t, s.read("srv/comment-data/master.key") == "comment-key\n" && !s.exists("etc/nexterm/master.key"), "key not adopted")
		})
	}
}

func TestSystemdEmptyDataDirPinnedOnWorkingDirChange(t *testing.T) {
	for _, failure := range failures {
		t.Run("fail="+failure, func(t *testing.T) {
			s := newSandbox(t, stubOptions{})
			seedWorkingDirUnit(t, s, "/srv/old-wd")
			s.write("srv/old-wd/data/data.db", "db-bytes\n")
			s.write("srv/old-wd/data/master.key", "old-wd-key\n")
			s.write("etc/nexterm/nexterm.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=\nNEXTERM_WEB_ROOT=/opt/nexterm/web\nNEXTERM_DB=sqlite\n")
			s.write("etc/nexterm/onlyserver.env", "NEXTERM_LISTEN=127.0.0.1:8080\nNEXTERM_AUTH=on\nNEXTERM_DATA_DIR=/srv/old-wd/data\nNEXTERM_DB=sqlite\n")
			got := runWithFailure(t, s, s.payload("v2"), failure)
			expect(t, got.code == 0, "stderr: %s", got.stderr)
			values := s.envValues("etc/nexterm/nexterm.env")
			expectValue(t, values, "NEXTERM_DATA_DIR", "/srv/old-wd/data")
			expectValue(t, values, "NEXTERM_MASTER_KEY_FILE", "/srv/old-wd/data/master.key")
			expect(t, s.read("srv/old-wd/data/master.key") == "old-wd-key\n" && s.read("srv/old-wd/data/data.db") == "db-bytes\n", "old data changed")
			expect(t, !s.exists("etc/nexterm/master.key"), "no key may be generated")
		})
	}
}
