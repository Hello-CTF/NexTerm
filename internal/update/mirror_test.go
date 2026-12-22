package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const mirrorTestAsset = DefaultAssetURLPrefix + "v1.4.0/nexterm-desktop_linux_amd64_1.4.0.deb"

func releaseListServer(t *testing.T, status int, releases []Release, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if status != http.StatusOK {
			http.Error(response, http.StatusText(status), status)
			return
		}
		_ = json.NewEncoder(response).Encode(releases)
	}))
	t.Cleanup(server.Close)
	return server
}

func mirrorTestReleases(assetURL string) []Release {
	return []Release{{TagName: "v1.4.0", Assets: []Asset{{Name: "nexterm-desktop_linux_amd64_1.4.0.deb", BrowserDownloadURL: assetURL}}}}
}

func TestFetchReleasesFallsBackToTheIndexWhenTheAPIFails(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway} {
		var apiCalls, mirrorCalls atomic.Int32
		api := releaseListServer(t, status, nil, &apiCalls)
		mirror := releaseListServer(t, http.StatusOK, mirrorTestReleases(mirrorTestAsset), &mirrorCalls)
		manager := &Manager{APIURL: api.URL + "/releases", MirrorURL: mirror.URL + "/releases.json"}
		releases, err := manager.fetchReleases(context.Background())
		if err != nil {
			t.Fatalf("status %d: %v", status, err)
		}
		if len(releases) != 1 || releases[0].TagName != "v1.4.0" || apiCalls.Load() != 1 || mirrorCalls.Load() != 1 {
			t.Fatalf("status %d: releases = %+v, api calls = %d, mirror calls = %d", status, releases, apiCalls.Load(), mirrorCalls.Load())
		}
	}
}

func TestFetchReleasesFallsBackWhenTheAPIResponseIsInvalid(t *testing.T) {
	var mirrorCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte("<html>"))
	}))
	t.Cleanup(api.Close)
	mirror := releaseListServer(t, http.StatusOK, mirrorTestReleases(mirrorTestAsset), &mirrorCalls)
	manager := &Manager{APIURL: api.URL, MirrorURL: mirror.URL}
	if releases, err := manager.fetchReleases(context.Background()); err != nil || len(releases) != 1 {
		t.Fatalf("releases = %+v, err = %v", releases, err)
	}
}

func TestFetchReleasesSkipsTheIndexWhenTheAPIAnswers(t *testing.T) {
	var apiCalls, mirrorCalls atomic.Int32
	api := releaseListServer(t, http.StatusOK, []Release{}, &apiCalls)
	mirror := releaseListServer(t, http.StatusOK, mirrorTestReleases(mirrorTestAsset), &mirrorCalls)
	manager := &Manager{APIURL: api.URL, MirrorURL: mirror.URL}
	releases, err := manager.fetchReleases(context.Background())
	if err != nil || len(releases) != 0 {
		t.Fatalf("an empty API answer must be used as is: %+v, %v", releases, err)
	}
	if mirrorCalls.Load() != 0 {
		t.Fatalf("the index was requested %d times", mirrorCalls.Load())
	}
}

func TestFetchReleasesReportsBothFailures(t *testing.T) {
	var apiCalls, mirrorCalls atomic.Int32
	api := releaseListServer(t, http.StatusForbidden, nil, &apiCalls)
	mirror := releaseListServer(t, http.StatusNotFound, nil, &mirrorCalls)
	manager := &Manager{APIURL: api.URL, MirrorURL: mirror.URL}
	_, err := manager.fetchReleases(context.Background())
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchReleasesRejectsAnIndexWithForeignAssetURLs(t *testing.T) {
	for _, assetURL := range []string{
		"https://example.com/Hello-CTF/NexTerm/releases/download/v1.4.0/x.deb",
		"http://github.com/Hello-CTF/NexTerm/releases/download/v1.4.0/x.deb",
		"https://github.com/Hello-CTF/NexTerm/releases/download/../../../other/repo/x.deb",
		"https://github.com/Other/NexTerm/releases/download/v1.4.0/x.deb",
	} {
		var apiCalls, mirrorCalls atomic.Int32
		api := releaseListServer(t, http.StatusForbidden, nil, &apiCalls)
		mirror := releaseListServer(t, http.StatusOK, mirrorTestReleases(assetURL), &mirrorCalls)
		manager := &Manager{APIURL: api.URL, MirrorURL: mirror.URL}
		releases, err := manager.fetchReleases(context.Background())
		if err == nil || !strings.Contains(err.Error(), "untrusted address") {
			t.Fatalf("%s: releases = %+v, err = %v", assetURL, releases, err)
		}
	}
}

func TestFetchReleasesRejectsAnIndexWithAForeignReleasePage(t *testing.T) {
	var apiCalls, mirrorCalls atomic.Int32
	releases := mirrorTestReleases(mirrorTestAsset)
	releases[0].HTMLURL = "https://example.com/phish"
	api := releaseListServer(t, http.StatusForbidden, nil, &apiCalls)
	mirror := releaseListServer(t, http.StatusOK, releases, &mirrorCalls)
	manager := &Manager{APIURL: api.URL, MirrorURL: mirror.URL}
	if _, err := manager.fetchReleases(context.Background()); err == nil || !strings.Contains(err.Error(), "untrusted page") {
		t.Fatalf("err = %v", err)
	}
	releases[0].HTMLURL = "https://github.com/Hello-CTF/NexTerm/releases/tag/v1.4.0"
	mirror = releaseListServer(t, http.StatusOK, releases, &mirrorCalls)
	manager.MirrorURL = mirror.URL
	if _, err := manager.fetchReleases(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultSourcesRestrictAssetURLs(t *testing.T) {
	manager := &Manager{}
	if manager.releasesMirror() != DefaultReleasesMirror || manager.assetURLPrefix() != DefaultAssetURLPrefix {
		t.Fatalf("mirror = %q, prefix = %q", manager.releasesMirror(), manager.assetURLPrefix())
	}
	custom := &Manager{APIURL: "http://127.0.0.1:1/releases"}
	if custom.releasesMirror() != "" || custom.assetURLPrefix() != "" {
		t.Fatalf("a custom API must not fall back to the official index: mirror = %q, prefix = %q", custom.releasesMirror(), custom.assetURLPrefix())
	}
}

func TestCheckUsesTheIndexWhenTheAPIIsRateLimited(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	var apiCalls atomic.Int32
	api := releaseListServer(t, http.StatusForbidden, nil, &apiCalls)
	manager := &Manager{
		CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(),
		APIURL: api.URL, MirrorURL: server.URL + "/releases", AssetURLPrefix: server.URL + "/assets/",
	}
	status := manager.Check(context.Background())
	if !status.Available || status.Version != "0.3.0" || status.UnavailableReason != "" || apiCalls.Load() != 1 {
		t.Fatalf("status = %+v, api calls = %d", status, apiCalls.Load())
	}
}

func TestCheckRejectsAnIndexWithForeignAssets(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	var apiCalls atomic.Int32
	api := releaseListServer(t, http.StatusForbidden, nil, &apiCalls)
	manager := &Manager{
		CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(),
		APIURL: api.URL, MirrorURL: server.URL + "/releases",
	}
	status := manager.Check(context.Background())
	if status.Available || !strings.Contains(status.UnavailableReason, "untrusted address") {
		t.Fatalf("status = %+v", status)
	}
}
