package kube

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// Helm v3 keeps each revision of a release in its own Secret (type helm.sh/release.v1) or, with the configmap
// driver, ConfigMap, labelled owner=helm, name, version and status. The "release" entry is the release JSON,
// gzip-compressed and base64-encoded; the Secret API adds its own base64 layer on top. Releases are read here
// without the Helm SDK.
const (
	helmSecretType = "helm.sh/release.v1"
	helmOwnerLabel = "owner=helm"
	// helmMaxDecoded bounds the decompressed JSON of one release; helmMaxDepth bounds its nesting.
	helmMaxDecoded = 32 << 20
	helmMaxDepth   = 200
	// helmMaxRecords bounds the storage objects one list reads, helmMaxReleases the releases it decodes.
	helmMaxRecords  = 5000
	helmMaxReleases = 500
	// helmMaxHistory bounds the revisions a history decodes, newest first.
	helmMaxHistory = 50
	// helmReadParallelism bounds the release objects read at once.
	helmReadParallelism = 8

	// HelmDriverSecret and HelmDriverConfigMap name the storage of a release.
	HelmDriverSecret    = "secret"
	HelmDriverConfigMap = "configmap"
)

var gzipMagic = []byte{0x1f, 0x8b, 0x08}

// HelmRelease is one release revision as list and history show it.
type HelmRelease struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	Revision     int    `json:"revision"`
	Status       string `json:"status"`
	Chart        string `json:"chart"`
	ChartVersion string `json:"chartVersion"`
	AppVersion   string `json:"appVersion,omitempty"`
	Updated      string `json:"updated,omitempty"`
	Description  string `json:"description,omitempty"`
	Driver       string `json:"driver"`
	// Error is set when the revision's storage object could not be decoded.
	Error string `json:"error,omitempty"`
	// Mismatch is set when the release JSON names another release, namespace or revision than its storage object;
	// the storage object's labels and namespace are shown, and such a release is not uninstalled.
	Mismatch bool `json:"mismatch,omitempty"`
}

type HelmReleaseList struct {
	Releases []HelmRelease `json:"releases"`
	// Warnings name what could not be read, such as ConfigMap storage the credentials may not list.
	Warnings  []string `json:"warnings,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

// HelmReleaseDetail is one revision with its values, rendered manifest and notes, credentials redacted.
type HelmReleaseDetail struct {
	HelmRelease
	// Values are the user-supplied values; ComputedValues merge them over the chart's defaults.
	Values         string `json:"values"`
	ComputedValues string `json:"computedValues"`
	Manifest       string `json:"manifest"`
	Notes          string `json:"notes,omitempty"`
}

// helmRecord is the part of the release JSON the views use; templates and files are never kept.
type helmRecord struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Version   int    `json:"version"`
	Info      struct {
		LastDeployed string `json:"last_deployed"`
		Description  string `json:"description"`
		Status       string `json:"status"`
		Notes        string `json:"notes"`
	} `json:"info"`
	Chart struct {
		Metadata struct {
			Name       string `json:"name"`
			Version    string `json:"version"`
			AppVersion string `json:"appVersion"`
		} `json:"metadata"`
		Values map[string]any `json:"values"`
	} `json:"chart"`
	Config   map[string]any `json:"config"`
	Manifest string         `json:"manifest"`
}

// helmRef is one storage object of a release revision, read from its labels.
type helmRef struct {
	driver    string
	object    string
	namespace string
	release   string
	revision  int
	status    string
}

var (
	errHelmTooLarge = ipc.NewError(ipc.CodeIO, msg.T("The Helm release is larger than 32 MiB when decompressed"))
	errHelmTooDeep  = ipc.NewError(ipc.CodeIO, msg.T("The Helm release nests too deeply"))
)

// helmDecodeError reports a release whose storage is not Helm's encoding.
func helmDecodeError(err error) error {
	return ipc.WrapError(ipc.CodeIO, msg.T("The Helm release is not in Helm's storage format"), err)
}

// jsonDepthWithin reports whether the objects and arrays of a JSON text nest at most max levels deep.
func jsonDepthWithin(data []byte, max int) bool {
	depth := 0
	inString, escaped := false, false
	for _, b := range data {
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > max {
				return false
			}
		case '}', ']':
			depth--
		}
	}
	return true
}

// summary is a row of a release: the storage object's labels and namespace name it, whatever the JSON says.
func (r helmRecord) summary(ref helmRef) HelmRelease {
	release := headRelease(ref, helmHead{})
	release.Status = firstOf(r.Info.Status, ref.status)
	release.Chart, release.ChartVersion, release.AppVersion = r.Chart.Metadata.Name, r.Chart.Metadata.Version, r.Chart.Metadata.AppVersion
	release.Updated, release.Description = r.Info.LastDeployed, r.Info.Description
	release.Mismatch = r.mismatch(ref)
	return release
}

// mismatch reports whether the release JSON names another release than its storage object.
func (r helmRecord) mismatch(ref helmRef) bool {
	return (r.Name != "" && r.Name != ref.release) || (r.Namespace != "" && r.Namespace != ref.namespace) || (r.Version != 0 && r.Version != ref.revision)
}

func headRelease(ref helmRef, head helmHead) HelmRelease {
	return HelmRelease{
		Name: ref.release, Namespace: ref.namespace, Revision: ref.revision, Status: firstOf(head.Info.Status, ref.status),
		Chart: head.Chart.Name, ChartVersion: head.Chart.Version, AppVersion: head.Chart.AppVersion,
		Updated: head.Info.LastDeployed, Description: head.Info.Description, Driver: ref.driver,
	}
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// helmRefs lists the storage objects of the releases of a namespace (all namespaces when empty), optionally of one
// release, by their labels only. Secrets are required; ConfigMap storage is optional and its failure is a warning.
func (c *client) helmRefs(ctx context.Context, namespace, release string) ([]helmRef, []string, bool, error) {
	selector := helmOwnerLabel
	if release != "" {
		selector += ",name=" + release
	}
	secrets, truncated, err := c.helmRefList(ctx, "secrets", namespace, selector, HelmDriverSecret)
	if err != nil {
		return nil, nil, false, err
	}
	var warnings []string
	configMaps, more, err := c.helmRefList(ctx, "configmaps", namespace, selector, HelmDriverConfigMap)
	if err != nil {
		warnings = append(warnings, msg.Sprintf("Releases stored in ConfigMaps could not be read: %s", errorText(err)))
	}
	return append(secrets, configMaps...), warnings, truncated || more, nil
}

func (c *client) helmRefList(ctx context.Context, resource, namespace, selector, driver string) ([]helmRef, bool, error) {
	path := "/api/v1/" + resource
	if namespace != "" {
		path = "/api/v1/namespaces/" + url.PathEscape(namespace) + "/" + resource
	}
	query := url.Values{"labelSelector": {selector}, "limit": {"500"}}
	if driver == HelmDriverSecret {
		query.Set("fieldSelector", "type="+helmSecretType)
	}
	var refs []helmRef
	for {
		data, err := c.do(ctx, request{method: http.MethodGet, path: path, query: query, accept: acceptMetadataList})
		if err != nil {
			return nil, false, err
		}
		var page struct {
			listContinue
			Items []struct {
				Metadata struct {
					Name      string            `json:"name"`
					Namespace string            `json:"namespace"`
					Labels    map[string]string `json:"labels"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, false, err
		}
		for _, item := range page.Items {
			labels := item.Metadata.Labels
			revision, err := strconv.Atoi(labels["version"])
			if err != nil || labels["name"] == "" {
				continue
			}
			refs = append(refs, helmRef{driver: driver, object: item.Metadata.Name, namespace: item.Metadata.Namespace, release: labels["name"], revision: revision, status: labels["status"]})
		}
		if page.Metadata.Continue == "" || len(page.Items) == 0 {
			return refs, false, nil
		}
		if len(refs) >= helmMaxRecords {
			return refs, true, nil
		}
		query.Set("continue", page.Metadata.Continue)
	}
}

// readHelmText reads the release text of one storage object; the response is bounded by helmMaxObjectBytes.
func (c *client) readHelmText(ctx context.Context, ref helmRef) (string, error) {
	path := resourcePath(KubeResourceRef{Version: "v1", Resource: "secrets"}, true, ref.namespace, ref.object, "")
	if ref.driver == HelmDriverConfigMap {
		path = resourcePath(KubeResourceRef{Version: "v1", Resource: "configmaps"}, true, ref.namespace, ref.object, "")
	}
	data, err := c.do(ctx, request{method: http.MethodGet, path: path, maxBytes: helmMaxObjectBytes})
	if err != nil {
		return "", err
	}
	var object struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(data, &object); err != nil {
		return "", helmDecodeError(err)
	}
	text, ok := object.Data["release"]
	if !ok {
		return "", helmDecodeError(errors.New("no release entry"))
	}
	if ref.driver == HelmDriverSecret {
		// The API returns Secret data base64-encoded; Helm's own text is inside.
		inner, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			return "", helmDecodeError(err)
		}
		text = string(inner)
	}
	return text, nil
}

// readHelm reads and decodes one whole revision.
func (c *client) readHelm(ctx context.Context, ref helmRef) (helmRecord, error) {
	text, err := c.readHelmText(ctx, ref)
	if err != nil {
		return helmRecord{}, err
	}
	return decodeHelmRelease(text)
}

// readHelmRows reads the list rows of storage objects with bounded concurrency. Each goroutine decodes only the
// release's head and keeps the row, so memory stays bounded however large the releases are: each row keeps at
// most its fixed share of the request budget and skips at most helmMaxDecoded bytes. A failed object becomes a row
// with its error.
func (c *client) readHelmRows(ctx context.Context, refs []helmRef) []HelmRelease {
	rows := make([]HelmRelease, len(refs))
	allowance := helmRowAllowance(len(refs))
	slots := make(chan struct{}, helmReadParallelism)
	var wait sync.WaitGroup
	for index, ref := range refs {
		slots <- struct{}{}
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer func() { <-slots }()
			text, err := c.readHelmText(ctx, ref)
			if err != nil {
				rows[index] = helmFailure(ref, err)
				return
			}
			head, err := decodeHelmHead(text, allowance)
			if err != nil {
				rows[index] = helmFailure(ref, err)
				return
			}
			rows[index] = headRelease(ref, head)
		}()
	}
	wait.Wait()
	return rows
}

func helmKey(ref helmRef) string { return ref.namespace + "/" + ref.release }

// latestRefs keeps the highest revision of every release, sorted by namespace and name.
func latestRefs(refs []helmRef) []helmRef {
	latest := map[string]helmRef{}
	for _, ref := range refs {
		if current, ok := latest[helmKey(ref)]; !ok || ref.revision > current.revision {
			latest[helmKey(ref)] = ref
		}
	}
	result := make([]helmRef, 0, len(latest))
	for _, ref := range latest {
		result = append(result, ref)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].namespace != result[j].namespace {
			return result[i].namespace < result[j].namespace
		}
		return result[i].release < result[j].release
	})
	return result
}

func helmFailure(ref helmRef, err error) HelmRelease {
	return HelmRelease{Name: ref.release, Namespace: ref.namespace, Revision: ref.revision, Status: ref.status, Driver: ref.driver, Error: errorText(err)}
}

func checkRelease(name string) error {
	if strings.TrimSpace(name) == "" {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The release name cannot be empty"))
	}
	if len(name) > 53 || !releaseName.MatchString(name) {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("%q is not a valid Helm release name", name))
	}
	return nil
}

// releaseName is Helm's release name rule: a DNS-1123 label of at most 53 characters, dots allowed.
var releaseName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

func (c *client) helmReleases(ctx context.Context, namespace string) (HelmReleaseList, error) {
	refs, warnings, truncated, err := c.helmRefs(ctx, namespace, "")
	if err != nil {
		return HelmReleaseList{}, err
	}
	latest := latestRefs(refs)
	if len(latest) > helmMaxReleases {
		latest, truncated = latest[:helmMaxReleases], true
	}
	list := HelmReleaseList{Releases: c.readHelmRows(ctx, latest), Warnings: warnings, Truncated: truncated}
	return list, nil
}

// releaseRefs lists the revisions of one release, newest first.
func (c *client) releaseRefs(ctx context.Context, namespace, release string) ([]helmRef, error) {
	refs, _, _, err := c.helmRefs(ctx, namespace, release)
	if err != nil {
		return nil, err
	}
	kept := refs[:0]
	for _, ref := range refs {
		if ref.release == release && ref.namespace == namespace {
			kept = append(kept, ref)
		}
	}
	if len(kept) == 0 {
		return nil, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The Helm release %s was not found in namespace %s", release, namespace))
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].revision > kept[j].revision })
	return kept, nil
}

func (c *client) helmHistory(ctx context.Context, namespace, release string) ([]HelmRelease, error) {
	refs, err := c.releaseRefs(ctx, namespace, release)
	if err != nil {
		return nil, err
	}
	if len(refs) > helmMaxHistory {
		refs = refs[:helmMaxHistory]
	}
	history := c.readHelmRows(ctx, refs)
	return history, nil
}

// helmRevision reads one revision of a release; revision 0 is the newest.
func (c *client) helmRevision(ctx context.Context, namespace, release string, revision int) (helmRef, helmRecord, error) {
	refs, err := c.releaseRefs(ctx, namespace, release)
	if err != nil {
		return helmRef{}, helmRecord{}, err
	}
	ref := refs[0]
	if revision > 0 {
		found := false
		for _, candidate := range refs {
			if candidate.revision == revision {
				ref, found = candidate, true
				break
			}
		}
		if !found {
			return helmRef{}, helmRecord{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("Revision %d of the Helm release %s was not found", revision, release))
		}
	}
	record, err := c.readHelm(ctx, ref)
	if err != nil {
		return helmRef{}, helmRecord{}, err
	}
	return ref, record, nil
}

// detail redacts a revision for a read view. The values a redaction hides are also scrubbed wherever the chart
// rendered them: in the manifest, the notes and the description, plain or base64-encoded.
func (r helmRecord) detail(ref helmRef) HelmReleaseDetail {
	hidden := map[string]bool{}
	values := redactValues(cloneValue(r.Config), hidden)
	computed := redactValues(coalesceValues(cloneValue(r.Chart.Values), cloneValue(r.Config)), hidden)
	scrub := newScrubber(hidden)
	release := r.summary(ref)
	release.Description = scrub(release.Description)
	return HelmReleaseDetail{
		HelmRelease:    release,
		Values:         valuesYAML(values),
		ComputedValues: valuesYAML(computed),
		Manifest:       redactManifest(r.Manifest, scrub),
		Notes:          scrub(r.Info.Notes),
	}
}

// secretAssignment finds a credential written as key=value or key: value inside text, such as --password=x in
// container args, password=x in a configuration file a ConfigMap carries or "the password is x" in notes.
var secretAssignment = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:password|passwd|passphrase|pass\b|secret|token|api[_-]?key|cookie|credential)[a-z0-9_.-]*)(["']?[ \t]*(?:[=:]|[ \t]+is[ \t])[ \t]*["']?)([^\s"',;&]+)`)

// scrubText hides URL passwords and credential assignments in free text.
func scrubText(text string) string {
	text = redactURLs(text).(string)
	return secretAssignment.ReplaceAllStringFunc(text, func(match string) string {
		parts := secretAssignment.FindStringSubmatch(match)
		if parts[3] == redactedValue {
			return match
		}
		return parts[1] + parts[2] + redactedValue
	})
}

// helmScrubMin is the shortest hidden value scrubbed from rendered text; shorter ones match ordinary words.
const helmScrubMin = 8

// newScrubber returns a function that hides the given values, plain and base64-encoded, where they stand as a whole
// token, and the credentials scrubText finds.
func newScrubber(hidden map[string]bool) func(string) string {
	var needles []string
	for value := range hidden {
		needles = append(needles, value, base64.StdEncoding.EncodeToString([]byte(value)), base64.RawStdEncoding.EncodeToString([]byte(value)))
	}
	// Longer needles first, so a value that contains another is replaced whole.
	sort.Slice(needles, func(i, j int) bool { return len(needles[i]) > len(needles[j]) })
	return func(text string) string {
		for _, needle := range needles {
			text = replaceToken(text, needle)
		}
		return scrubText(text)
	}
}

func tokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

// replaceToken replaces needle in text where it is not part of a longer word: the bytes around it are not
// letters, digits, underscores or hyphens.
func replaceToken(text, needle string) string {
	if needle == "" || !strings.Contains(text, needle) {
		return text
	}
	var out strings.Builder
	for {
		index := strings.Index(text, needle)
		if index < 0 {
			out.WriteString(text)
			return out.String()
		}
		end := index + len(needle)
		if (index > 0 && tokenByte(text[index-1])) || (end < len(text) && tokenByte(text[end])) {
			out.WriteString(text[:index+1])
			text = text[index+1:]
			continue
		}
		out.WriteString(text[:index] + redactedValue)
		text = text[end:]
	}
}

// credentialWords are the key segments that name a credential; credentialPairs are two segments that do together.
var (
	credentialWords = map[string]bool{
		"password": true, "passwords": true, "passwd": true, "pass": true, "secret": true, "secrets": true, "token": true, "tokens": true,
		"apikey": true, "apikeys": true, "accesskey": true, "secretkey": true, "privatekey": true, "credential": true, "credentials": true,
		"authtoken": true, "cookie": true, "cookies": true, "passphrase": true, "dsn": true, "connectionstring": true,
	}
	credentialPairs = map[string]bool{
		"apikey": true, "apikeys": true, "accesskey": true, "secretkey": true, "privatekey": true, "authtoken": true, "connectionstring": true,
	}
)

// keySegments splits a key at separators and camelCase boundaries, lowercased: dbPass gives db and pass,
// API_KEY gives api and key.
func keySegments(key string) []string {
	var segments []string
	var current []rune
	runes := []rune(key)
	flush := func() {
		if len(current) > 0 {
			segments = append(segments, strings.ToLower(string(current)))
			current = current[:0]
		}
	}
	for index, r := range runes {
		switch {
		case r == '_' || r == '-' || r == '.' || r == ' ':
			flush()
			continue
		case unicode.IsUpper(r) && index > 0 && (unicode.IsLower(runes[index-1]) || (index+1 < len(runes) && unicode.IsLower(runes[index+1]) && unicode.IsUpper(runes[index-1]))):
			flush()
		}
		current = append(current, r)
	}
	flush()
	return segments
}

// credentialKey reports whether a values key names a credential: the whole key, one of its segments or two adjacent
// segments is a credential word. key, auth or user alone do not.
func credentialKey(key string) bool {
	segments := keySegments(key)
	if credentialWords[strings.Join(segments, "")] {
		return true
	}
	for index, segment := range segments {
		if credentialWords[segment] || (index > 0 && credentialPairs[segments[index-1]+segment]) {
			return true
		}
	}
	return false
}

// scrubStrings applies scrub to every string of a value, in place.
func scrubStrings(value any, scrub func(string) string) any {
	switch typed := value.(type) {
	case string:
		return scrub(typed)
	case map[string]any:
		for key, item := range typed {
			typed[key] = scrubStrings(item, scrub)
		}
	case []any:
		for index, item := range typed {
			typed[index] = scrubStrings(item, scrub)
		}
	}
	return value
}

func valuesYAML(value any) string {
	if values, ok := value.(map[string]any); !ok || len(values) == 0 {
		return "{}\n"
	}
	data, err := yaml.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}

func cloneValue[T any](value T) any {
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var clone any
	if json.Unmarshal(data, &clone) != nil {
		return nil
	}
	return clone
}

// coalesceValues merges user values over chart defaults as Helm does for the top-level chart: maps merge key by
// key, any other user value replaces the default, and a null user value removes the key. Subchart scoping and
// global values are not resolved.
func coalesceValues(defaults, overrides any) any {
	base, baseMap := defaults.(map[string]any)
	over, overMap := overrides.(map[string]any)
	if !overMap {
		if overrides == nil {
			return defaults
		}
		return overrides
	}
	if !baseMap {
		base = map[string]any{}
	}
	for key, value := range over {
		if value == nil {
			delete(base, key)
			continue
		}
		if existing, ok := base[key]; ok {
			if _, isMap := value.(map[string]any); isMap {
				base[key] = coalesceValues(existing, value)
				continue
			}
		}
		base[key] = value
	}
	return base
}

// RedactValues hides credentials in Helm values, in place: every string and number beneath a key that names a
// credential (credentialKey), the value of {name, value} pairs whose name does, and the password of every URL in a
// string.
func RedactValues(value any) any { return redactValues(value, nil) }

// redactValues redacts like RedactValues and records in hidden every string of at least helmScrubMin characters it
// hides.
func redactValues(value any, hidden map[string]bool) any {
	switch typed := value.(type) {
	case map[string]any:
		name, _ := typed["name"].(string)
		if _, hasValue := typed["value"]; hasValue && name != "" && credentialKey(name) {
			typed["value"] = redactLeaves(typed["value"], hidden)
		}
		for key, item := range typed {
			if credentialKey(key) {
				typed[key] = redactLeaves(item, hidden)
				continue
			}
			typed[key] = redactValues(item, hidden)
		}
		return typed
	case []any:
		for index, item := range typed {
			typed[index] = redactValues(item, hidden)
		}
		return typed
	default:
		return redactURLs(value)
	}
}

// redactLeaves replaces every string and number beneath a credential-like key, keeping the structure and switches.
func redactLeaves(value any, hidden map[string]bool) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			typed[key] = redactLeaves(item, hidden)
		}
		return typed
	case []any:
		for index, item := range typed {
			typed[index] = redactLeaves(item, hidden)
		}
		return typed
	default:
		if redactable(value) {
			if text, ok := value.(string); ok && hidden != nil && len(text) >= helmScrubMin && text != redactedValue {
				hidden[text] = true
			}
			return redactedValue
		}
		return value
	}
}

// redactable reports whether a value can hold a credential by itself: strings and numbers, but not switches or
// empty values.
func redactable(value any) bool {
	switch typed := value.(type) {
	case string:
		return typed != ""
	case float64, int, int64:
		return true
	default:
		return false
	}
}

// manifestObject is one object of a rendered manifest with the "# Source:" comments of its document; Err is set
// when the document could not be read.
type manifestObject struct {
	sources []string
	object  map[string]any
	err     error
}

// manifestObjects reads every document of a rendered manifest, expanding Lists into their items. Unlike create
// from YAML it has no document limit: the release already exists.
func manifestObjects(manifest string) ([]manifestObject, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(manifest)))
	var objects []manifestObject
	for {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return objects, nil
		}
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(document)) == 0 {
			continue
		}
		// Only the comments that open the document name its source; a "# Source:" line inside a block scalar is
		// content.
		var sources []string
		for _, line := range strings.Split(string(document), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || trimmed == "---" {
				continue
			}
			if !strings.HasPrefix(trimmed, "#") {
				break
			}
			if strings.HasPrefix(trimmed, "# Source:") {
				sources = append(sources, trimmed)
			}
		}
		var object map[string]any
		if err := yaml.Unmarshal(document, &object); err != nil {
			objects = append(objects, manifestObject{sources: sources, err: err})
			continue
		}
		if object == nil {
			continue
		}
		if kind, _ := object["kind"].(string); strings.HasSuffix(kind, "List") && object["items"] != nil {
			items, _ := object["items"].([]any)
			for _, item := range items {
				itemObject, ok := item.(map[string]any)
				if !ok {
					objects = append(objects, manifestObject{sources: sources, err: errors.New("a list item is not an object")})
					continue
				}
				objects = append(objects, manifestObject{sources: sources, object: itemObject})
			}
			continue
		}
		objects = append(objects, manifestObject{sources: sources, object: object})
	}
}

// RedactManifest redacts each object of a rendered manifest like a read view (Secret values, credential-like
// environment values, URL passwords) and keeps the "# Source:" lines. A document that is not a readable object
// is left out, since it cannot be checked.
func RedactManifest(manifest string) string { return redactManifest(manifest, scrubText) }

// redactManifest redacts like RedactManifest and passes every string of every object through scrub.
func redactManifest(manifest string, scrub func(string) string) string {
	unreadable := "# " + msg.T("(this document could not be read and is not shown)") + "\n"
	objects, err := manifestObjects(manifest)
	if err != nil {
		return unreadable
	}
	var out strings.Builder
	for _, item := range objects {
		out.WriteString("---\n")
		for _, source := range item.sources {
			out.WriteString(source + "\n")
		}
		if item.err != nil {
			out.WriteString(unreadable)
			continue
		}
		RedactObject(KubeResourceRef{}, item.object)
		scrubStrings(item.object, scrub)
		data, err := yaml.Marshal(item.object)
		if err != nil {
			out.WriteString(unreadable)
			continue
		}
		out.Write(data)
	}
	return out.String()
}

func (s *Service) HelmReleases(ctx context.Context, assetID, namespace string) (HelmReleaseList, error) {
	if err := checkNamespace(namespace); err != nil {
		return HelmReleaseList{}, err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return HelmReleaseList{}, err
	}
	list, err := c.helmReleases(ctx, namespace)
	return list, IPCError(err)
}

func (s *Service) HelmHistory(ctx context.Context, assetID, namespace, release string) ([]HelmRelease, error) {
	if err := checkHelmTarget(namespace, release); err != nil {
		return nil, err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return nil, err
	}
	history, err := c.helmHistory(ctx, namespace, release)
	return history, IPCError(err)
}

func (s *Service) HelmRelease(ctx context.Context, assetID, namespace, release string, revision int) (HelmReleaseDetail, error) {
	if err := checkHelmTarget(namespace, release); err != nil {
		return HelmReleaseDetail{}, err
	}
	if revision < 0 {
		return HelmReleaseDetail{}, ipc.NewError(ipc.CodeBadParam, msg.T("The revision cannot be negative"))
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return HelmReleaseDetail{}, err
	}
	ref, record, err := c.helmRevision(ctx, namespace, release, revision)
	if err != nil {
		return HelmReleaseDetail{}, IPCError(err)
	}
	return record.detail(ref), nil
}

// checkHelmTarget requires the namespace of a release, which names its storage.
func checkHelmTarget(namespace, release string) error {
	if strings.TrimSpace(namespace) == "" {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The namespace of the release cannot be empty"))
	}
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	return checkRelease(release)
}
