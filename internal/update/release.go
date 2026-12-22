package update

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/releasesig"
)

const DefaultReleasesAPI = "https://api.github.com/repos/Hello-CTF/NexTerm/releases"

// DefaultReleasesMirror is the release index the Pages workflow publishes from the API, in the same format.
const DefaultReleasesMirror = "https://nexterm.work/releases.json"

// DefaultAssetURLPrefix is where every asset of an official release is downloaded from.
const DefaultAssetURLPrefix = "https://github.com/Hello-CTF/NexTerm/releases/download/"

// defaultReleasePagePrefix is where the release page of an official release lives.
const defaultReleasePagePrefix = "https://github.com/Hello-CTF/NexTerm/releases/"

const releasesPageSize = 100

// maxReleaseListSize bounds a release list; a full page of 100 releases with notes and assets is far smaller.
const maxReleaseListSize = 8 << 20

// releaseSourceTimeout bounds the API request so a hanging API leaves time for the release index.
const releaseSourceTimeout = apiTimeout / 2

const (
	checksumsAssetName         = "SHA256SUMS"
	checksumSignatureAssetName = checksumsAssetName + ".minisig"
	maxChecksumManifestSize    = 1 << 20
	maxMinisignSignatureSize   = 16 << 10
)

type Release struct {
	TagName string `json:"tag_name"`
	Name    string `json:"name"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	// PublishedAt is zero for drafts and when the API omits it.
	PublishedAt time.Time `json:"published_at"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	Assets      []Asset   `json:"assets"`
}

type Asset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func (release Release) version() string {
	return trimTagPrefix(release.TagName)
}

func trimTagPrefix(tag string) string {
	if len(tag) > 1 && tag[0] == 'v' {
		return tag[1:]
	}
	return tag
}

// fetchReleases lists the releases from the GitHub API and, when that fails (rate limiting answers anonymous clients
// with 403), from the release index the Pages workflow publishes. Both sources go through the same decoding and asset
// address check, and every release still has to pass the signed checksum verification before it is installed.
func (m *Manager) fetchReleases(ctx context.Context) ([]Release, error) {
	apiCtx, cancel := context.WithTimeout(ctx, releaseSourceTimeout)
	releases, apiErr := m.fetchReleasesAPI(apiCtx)
	cancel()
	if apiErr == nil {
		return releases, nil
	}
	mirror := m.releasesMirror()
	if mirror == "" || ctx.Err() != nil {
		return nil, apiErr
	}
	releases, mirrorErr := m.fetchReleaseIndex(ctx, mirror)
	if mirrorErr != nil {
		return nil, msg.Errorf("The releases could not be loaded from the GitHub API: %w; nor from the release index: %w", apiErr, mirrorErr)
	}
	return releases, nil
}

func (m *Manager) fetchReleasesAPI(ctx context.Context) ([]Release, error) {
	endpoint, err := url.Parse(m.releasesAPI())
	if err != nil {
		return nil, err
	}
	// GitHub returns 30 releases per page by default; a run of release candidates must not push stable releases
	// off the page, so ask for the maximum.
	values := endpoint.Query()
	values.Set("per_page", strconv.Itoa(releasesPageSize))
	endpoint.RawQuery = values.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "NexTerm-updater")
	response, err := m.httpClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, msg.Errorf("GitHub Releases API returned %s", response.Status)
	}
	return m.decodeReleases(response.Body)
}

func (m *Manager) fetchReleaseIndex(ctx context.Context, endpoint string) ([]Release, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "NexTerm-updater")
	response, err := m.httpClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, msg.Errorf("The release index returned %s", response.Status)
	}
	return m.decodeReleases(response.Body)
}

func (m *Manager) decodeReleases(body io.Reader) ([]Release, error) {
	contents, err := io.ReadAll(io.LimitReader(body, maxReleaseListSize+1))
	if err != nil {
		return nil, msg.Errorf("Failed to parse the releases response: %w", err)
	}
	if len(contents) > maxReleaseListSize {
		return nil, msg.Errorf("The releases response exceeds the size limit of %d bytes", maxReleaseListSize)
	}
	var releases []Release
	if err := json.Unmarshal(contents, &releases); err != nil {
		return nil, msg.Errorf("Failed to parse the releases response: %w", err)
	}
	if prefix := m.assetURLPrefix(); prefix != "" {
		for _, release := range releases {
			// The release page is offered as a link; an official listing may only point at the repository.
			if prefix == DefaultAssetURLPrefix && release.HTMLURL != "" && !trustedURL(release.HTMLURL, defaultReleasePagePrefix) {
				return nil, msg.Errorf("Release %s links to an untrusted page: %s", release.TagName, release.HTMLURL)
			}
			for _, asset := range release.Assets {
				if !trustedURL(asset.BrowserDownloadURL, prefix) {
					return nil, msg.Errorf("Release %s lists %s at an untrusted address: %s", release.TagName, asset.Name, asset.BrowserDownloadURL)
				}
			}
		}
	}
	return releases, nil
}

// trustedURL reports whether raw has the prefix's scheme and host and a cleaned path under the prefix's path,
// so neither another host nor a dot segment can lead out of the repository's releases.
func trustedURL(raw, prefix string) bool {
	want, err := url.Parse(prefix)
	if err != nil {
		return false
	}
	got, err := url.Parse(raw)
	if err != nil || got.Scheme != want.Scheme || got.Host != want.Host || got.User != nil || got.RawPath != "" {
		return false
	}
	return got.Path == path.Clean(got.Path) && strings.HasPrefix(got.Path, want.Path)
}

// checksums is a release's SHA256SUMS as fetched: the exact manifest and signature bytes are kept so a staged
// package can be verified against them again, offline, before it is applied.
type checksums struct {
	sums      map[string]string
	manifest  []byte
	signature []byte
}

func (m *Manager) fetchChecksums(ctx context.Context, release Release) (checksums, error) {
	trust, required, err := m.minisignTrust()
	if err != nil {
		return checksums{}, err
	}
	checksumAsset, ok := findReleaseAsset(release, checksumsAssetName)
	if !ok || checksumAsset.BrowserDownloadURL == "" {
		return checksums{}, msg.Errorf("release %s is missing %s", release.TagName, checksumsAssetName)
	}
	var signatureAsset Asset
	if required {
		signatureAsset, ok = findReleaseAsset(release, checksumSignatureAssetName)
		if !ok || signatureAsset.BrowserDownloadURL == "" {
			return checksums{}, msg.Errorf("release %s is missing %s, and signature verification is enabled", release.TagName, checksumSignatureAssetName)
		}
	}
	contents, err := m.fetchReleaseAssetBytes(ctx, checksumAsset, maxChecksumManifestSize)
	if err != nil {
		return checksums{}, err
	}
	var signature []byte
	if required {
		signature, err = m.fetchReleaseAssetBytes(ctx, signatureAsset, maxMinisignSignatureSize)
		if err != nil {
			return checksums{}, err
		}
	}
	sums, err := verifyChecksums(contents, signature, trust, required, release.version())
	if err != nil {
		return checksums{}, err
	}
	return checksums{sums: sums, manifest: contents, signature: signature}, nil
}

// verifyChecksums checks the manifest's minisign signature when signatures are required, binding it to version
// through the trusted comment so the signed sums of another release cannot be replayed, then parses it.
func verifyChecksums(manifest, signature []byte, trust releasesig.PublicKey, required bool, version string) (map[string]string, error) {
	if required {
		if len(signature) == 0 {
			return nil, msg.Errorf("%s is missing, and signature verification is enabled", checksumSignatureAssetName)
		}
		if err := releasesig.Verify(manifest, signature, trust, releasesig.ChecksumsTrustedComment(version)); err != nil {
			return nil, msg.Errorf("minisign verification of %s failed: %w", checksumsAssetName, err)
		}
	}
	sums, err := parseSHA256SUMS(bytes.NewReader(manifest))
	if err != nil {
		return nil, msg.Errorf("Failed to parse %s: %w", checksumsAssetName, err)
	}
	return sums, nil
}

func findReleaseAsset(release Release, name string) (Asset, bool) {
	for _, asset := range release.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return Asset{}, false
}

func (m *Manager) fetchReleaseAsset(ctx context.Context, asset Asset) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "NexTerm-updater")
	response, err := m.httpClient().Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, msg.Errorf("Downloading %s returned %s", asset.Name, response.Status)
	}
	return response, nil
}

func (m *Manager) fetchReleaseAssetBytes(ctx context.Context, asset Asset, limit int64) ([]byte, error) {
	response, err := m.fetchReleaseAsset(ctx, asset)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return readReleaseAsset(response.Body, asset.Name, limit)
}

func readReleaseAsset(reader io.Reader, name string, limit int64) ([]byte, error) {
	contents, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, msg.Errorf("Failed to download %s: %w", name, err)
	}
	if int64(len(contents)) > limit {
		return nil, msg.Errorf("%s exceeds the size limit of %d bytes", name, limit)
	}
	return contents, nil
}

// selectRelease picks the latest release visible on the channel that is newer than the current version. The
// running build never influences the channel: a stable channel on an RC build waits for a newer stable release
// and never downgrades. A current version that cannot be parsed (dev builds) accepts any visible release.
func selectRelease(releases []Release, current string, channel ReleaseChannel) (Release, bool) {
	candidates := candidateReleases(releases, current, channel)
	if len(candidates) == 0 {
		return Release{}, false
	}
	return candidates[0], true
}

// candidateReleases lists the releases visible on the channel that are newer than the current version, newest
// first; releases that compare equal keep the API order.
func candidateReleases(releases []Release, current string, channel ReleaseChannel) []Release {
	var candidates []Release
	for _, release := range releases {
		if releaseVisibleOn(release, channel) && isNewerVersion(release.version(), current) {
			candidates = append(candidates, release)
		}
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		return compareMustParse(candidates[left].version(), candidates[right].version()) > 0
	})
	return candidates
}

func compareMustParse(left, right string) int {
	leftVersion, leftOK := parseVersion(left)
	rightVersion, rightOK := parseVersion(right)
	if !leftOK || !rightOK {
		return 0
	}
	return compareVersions(leftVersion, rightVersion)
}
