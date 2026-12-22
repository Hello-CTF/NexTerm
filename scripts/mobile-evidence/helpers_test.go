package main

import (
	"archive/zip"
	"bytes"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
)

func bundleBytes(t *testing.T, version, commit string) []byte {
	t.Helper()
	helpers := map[string][]byte{}
	for _, name := range helperbundle.Names() {
		helpers[name] = bytes.Repeat([]byte(name), 1000)
	}
	var out bytes.Buffer
	if err := helperbundle.Write(&out, version, commit, helpers); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func helperAssertion(t *testing.T, id string, files map[string][]byte) assertion {
	t.Helper()
	file := filepath.Join(t.TempDir(), "package.zip")
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(out)
	for name, content := range files {
		// Raw entries record their sizes in the local header, which the checker requires.
		entry, err := writer.CreateRaw(&zip.FileHeader{
			Name: name, Method: zip.Store, CRC32: crc32.ChecksumIEEE(content),
			CompressedSize64: uint64(len(content)), UncompressedSize64: uint64(len(content)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	limit, err := readLimits()
	if err != nil {
		t.Fatal(err)
	}
	checker := &checker{file: file, id: id, version: "1.2.3", limits: limit}
	if err := checker.run(); err != nil {
		t.Fatal(err)
	}
	for _, item := range checker.assertions {
		if item.ID == "helper-bundle" {
			return item
		}
	}
	t.Fatalf("no helper-bundle assertion in %+v", checker.assertions)
	return assertion{}
}

func TestPackagesMustEmbedTheHelpersOfTheirRelease(t *testing.T) {
	t.Setenv("GITHUB_SHA", "abc")
	good := append([]byte("app code"), bundleBytes(t, "1.2.3", "abc")...)
	damaged := bytes.Clone(good)
	damaged[len(damaged)-20] ^= 0xff
	const arm, intel = "lib/arm64-v8a/libwails.so", "lib/x86_64/libwails.so"
	for name, test := range map[string]struct {
		id, status, detail string
		files              map[string][]byte
	}{
		"apk":              {"mobile-android", "passed", arm, map[string][]byte{arm: good}},
		"ipa":              {"mobile-ios", "passed", iosExecutable, map[string][]byte{iosExecutable: good}},
		"apk without":      {"mobile-android", "failed", "no helper bundle", map[string][]byte{arm: []byte("app code")}},
		"ipa without":      {"mobile-ios", "failed", "no helper bundle", map[string][]byte{iosExecutable: []byte("app code")}},
		"one abi without":  {"mobile-android", "failed", intel, map[string][]byte{arm: good, intel: []byte("app code")}},
		"no library":       {"mobile-android", "failed", "no app binary", map[string][]byte{"classes.dex": []byte("dex")}},
		"damaged":          {"mobile-android", "failed", "damaged", map[string][]byte{arm: damaged}},
		"other version":    {"mobile-android", "failed", "version 1.2.2", map[string][]byte{arm: bundleBytes(t, "1.2.2", "abc")}},
		"other commit":     {"mobile-ios", "failed", "commit def", map[string][]byte{iosExecutable: bundleBytes(t, "1.2.3", "def")}},
		"helper file only": {"mobile-android", "failed", "no helper bundle", map[string][]byte{arm: []byte("x"), "assets/helpers.bundle": good}},
	} {
		t.Run(name, func(t *testing.T) {
			got := helperAssertion(t, test.id, test.files)
			if got.Status != test.status || !strings.Contains(got.Detail, test.detail) {
				t.Fatalf("assertion = %+v, want %s mentioning %q", got, test.status, test.detail)
			}
		})
	}
}
