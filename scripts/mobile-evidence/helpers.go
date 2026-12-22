package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
)

// checkHelperBundle requires every app binary in the package to embed the complete, undamaged SSH helpers of the
// version and commit under test. Without them the app could not install persistent terminals on a host.
func (c *checker) checkHelperBundle() {
	names := []string{}
	for name := range c.manifest.entries {
		if c.id == "mobile-ios" && name == iosExecutable || c.id != "mobile-ios" && androidLibrary(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		c.add("helper-bundle", "failed", "package has no app binary that could embed the SSH helpers")
		return
	}
	sort.Strings(names)
	for _, name := range names {
		if err := c.verifyHelperBundle(name); err != nil {
			c.add("helper-bundle", "failed", fmt.Sprintf("%s: %v", name, err))
			return
		}
	}
	c.add("helper-bundle", "passed", fmt.Sprintf("%d SSH helpers of version %s embedded in %s", len(helperbundle.Names()), c.version, strings.Join(names, ", ")))
}

func (c *checker) verifyHelperBundle(name string) error {
	data, err := readEntry(c.handle, c.manifest.entries[name], maxExecutableBytes)
	if err != nil {
		return err
	}
	bundle, err := helperbundle.Find(data)
	if err != nil {
		return err
	}
	if bundle.Index.Version != c.version {
		return fmt.Errorf("the SSH helpers have version %s, want %s", bundle.Index.Version, c.version)
	}
	if commit := os.Getenv("GITHUB_SHA"); commit != "" && bundle.Index.Commit != commit {
		return fmt.Errorf("the SSH helpers have commit %s, want %s", bundle.Index.Commit, commit)
	}
	return bundle.Verify()
}

func androidLibrary(name string) bool {
	parts := strings.Split(name, "/")
	return len(parts) == 3 && parts[0] == "lib" && parts[2] == "libwails.so"
}
