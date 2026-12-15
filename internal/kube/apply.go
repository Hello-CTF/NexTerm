package kube

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

const (
	applyPatch = "application/apply-patch+yaml"
	// FieldManager names the app's changes in the objects' managed fields.
	FieldManager = "nexterm"
	// maxManifestBytes bounds an edited object or a create-from-YAML document set.
	maxManifestBytes = 4 << 20
	// maxManifestDocuments bounds the objects one create-from-YAML call may create.
	maxManifestDocuments = 100
	// maxChangedPaths bounds the changed fields a dry run reports.
	maxChangedPaths = 200
	// ConflictKind is the error detail kind of a server-side apply conflict.
	ConflictKind = "kube_field_conflict"
)

// Operation kinds of the YAML actions, also their audit kinds.
const (
	OperationApply  = "kube_apply"
	OperationCreate = "kube_create"
)

// KubeApplyResult reports an apply or its dry run. Changes are the field paths the apply changes, without values,
// so a Secret's data never leaves the cluster through the review.
type KubeApplyResult struct {
	DryRun    bool     `json:"dryRun"`
	Method    string   `json:"method"`
	Changes   []string `json:"changes"`
	Truncated bool     `json:"truncated,omitempty"`
}

// Apply methods.
const (
	MethodServerSide = "server-side"
	MethodMergePatch = "merge-patch"
)

// KubeFieldConflict is one field another manager owns.
type KubeFieldConflict struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// KubeConflictDetail is the detail of a server-side apply conflict; the viewer may apply again with force.
type KubeConflictDetail struct {
	Kind      string              `json:"kind"`
	Conflicts []KubeFieldConflict `json:"conflicts"`
}

// KubeCreateItem is the outcome of one document of a create-from-YAML call.
type KubeCreateItem struct {
	Index     int    `json:"index"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Created   bool   `json:"created"`
	Error     string `json:"error,omitempty"`
	// Deferred marks a document whose validation needs a namespace or a custom resource definition an earlier
	// document of the same YAML creates: it is checked when it is created, after them.
	Deferred bool `json:"deferred,omitempty"`
}

type KubeCreateResult struct {
	DryRun bool             `json:"dryRun"`
	Items  []KubeCreateItem `json:"items"`
	// Failed is true when a document failed; after a failed dry run nothing was created.
	Failed bool `json:"failed"`
}

// manifestDigest names a manifest in the production confirmation and the audit log without its content.
func manifestDigest(parts ...string) string {
	sum := sha256.New()
	for _, part := range parts {
		_, _ = io.WriteString(sum, part)
		_, _ = sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// editable strips the fields an editor must not send back: managed fields and the status, which the API server
// owns.
func editable(object map[string]any) map[string]any {
	if metadata, ok := object["metadata"].(map[string]any); ok {
		delete(metadata, "managedFields")
	}
	delete(object, "status")
	return object
}

// editYAML reads one object for editing.
func (c *client) editYAML(ctx context.Context, resource KubeResource, namespace, name string) (string, error) {
	var object map[string]any
	if err := c.getJSON(ctx, resourcePath(resource.ref(), resource.Namespaced, namespace, name, ""), nil, &object); err != nil {
		return "", err
	}
	data, err := yaml.Marshal(editable(object))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func parseObject(text string) (map[string]any, error) {
	if len(text) > maxManifestBytes {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The YAML is too large"))
	}
	var object map[string]any
	if err := yaml.Unmarshal([]byte(text), &object); err != nil {
		return nil, ipc.BadParam(msg.Errorf("The YAML cannot be read: %w", err))
	}
	if object == nil {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The YAML is empty"))
	}
	return object, nil
}

func stringField(object map[string]any, path ...string) string {
	var current any = object
	for _, key := range path {
		next, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = next[key]
	}
	text, _ := current.(string)
	return text
}

// checkTarget makes sure an edited object is still the object the editor opened.
func checkTarget(object map[string]any, resource KubeResource, namespace, name string) error {
	apiVersion := resource.Version
	if resource.Group != "" {
		apiVersion = resource.Group + "/" + resource.Version
	}
	if stringField(object, "apiVersion") != apiVersion || stringField(object, "kind") != resource.Kind {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The YAML must keep apiVersion %s and kind %s", apiVersion, resource.Kind))
	}
	if stringField(object, "metadata", "name") != name {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The YAML must keep the name %s; create a copy with Create from YAML instead", name))
	}
	if resource.Namespaced {
		objectNamespace := stringField(object, "metadata", "namespace")
		if objectNamespace != "" && objectNamespace != namespace {
			return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The YAML must keep the namespace %s", namespace))
		}
	}
	return nil
}

func applyQuery(dryRun, force bool) url.Values {
	query := url.Values{"fieldManager": {FieldManager}}
	if dryRun {
		query.Set("dryRun", "All")
	}
	if force {
		query.Set("force", "true")
	}
	return query
}

// apply changes one object to the edited YAML with server-side apply, or with a JSON merge patch from the opened
// YAML when the server has no server-side apply. It returns the object the server stored (or would store).
func (c *client) apply(ctx context.Context, resource KubeResource, namespace, name, original, edited string, dryRun, force bool) (map[string]any, string, error) {
	object, err := parseObject(edited)
	if err != nil {
		return nil, "", err
	}
	if err := checkTarget(object, resource, namespace, name); err != nil {
		return nil, "", err
	}
	// The status, managed fields and creation time are the server's; an apply must not claim them.
	editable(object)
	if metadata, ok := object["metadata"].(map[string]any); ok {
		delete(metadata, "creationTimestamp")
	}
	body, err := json.Marshal(object)
	if err != nil {
		return nil, "", err
	}
	path := resourcePath(resource.ref(), resource.Namespaced, namespace, name, "")
	data, err := c.do(ctx, request{method: http.MethodPatch, path: path, query: applyQuery(dryRun, force), body: body, contentType: applyPatch})
	method := MethodServerSide
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusUnsupportedMediaType {
		method = MethodMergePatch
		data, err = c.mergePatch(ctx, path, original, object, dryRun)
	}
	if err != nil {
		return nil, method, err
	}
	var stored map[string]any
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, method, err
	}
	return stored, method, nil
}

// mergePatch sends the difference between the opened and the edited object. The opened object's resourceVersion
// is kept, so a change made in the meantime fails as a conflict instead of being overwritten.
func (c *client) mergePatch(ctx context.Context, path, original string, edited map[string]any, dryRun bool) ([]byte, error) {
	base, err := parseObject(original)
	if err != nil {
		return nil, err
	}
	editable(base)
	if metadata, ok := base["metadata"].(map[string]any); ok {
		delete(metadata, "creationTimestamp")
	}
	patch := mergeDiff(base, edited)
	if version := stringField(base, "metadata", "resourceVersion"); version != "" {
		metadata, _ := patch["metadata"].(map[string]any)
		if metadata == nil {
			metadata = map[string]any{}
			patch["metadata"] = metadata
		}
		metadata["resourceVersion"] = version
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	query := url.Values{"fieldManager": {FieldManager}}
	if dryRun {
		query.Set("dryRun", "All")
	}
	return c.do(ctx, request{method: http.MethodPatch, path: path, query: query, body: body, contentType: mergePatch})
}

// mergeDiff is the JSON merge patch (RFC 7386) that turns from into to: removed keys are null, changed maps are
// patched key by key and every other changed value, lists included, is replaced.
func mergeDiff(from, to map[string]any) map[string]any {
	patch := map[string]any{}
	for key, value := range from {
		next, ok := to[key]
		if !ok || next == nil {
			if value != nil {
				patch[key] = nil
			}
			continue
		}
		fromMap, fromOK := value.(map[string]any)
		toMap, toOK := next.(map[string]any)
		if fromOK && toOK {
			if sub := mergeDiff(fromMap, toMap); len(sub) > 0 {
				patch[key] = sub
			}
			continue
		}
		if !reflect.DeepEqual(value, next) {
			patch[key] = next
		}
	}
	for key, value := range to {
		if _, ok := from[key]; !ok && value != nil {
			patch[key] = value
		}
	}
	return patch
}

// ignoredPaths are server-maintained fields a review does not list as changes.
var ignoredPaths = map[string]bool{
	"metadata.resourceVersion": true, "metadata.generation": true, "metadata.managedFields": true,
	"metadata.creationTimestamp": true, "metadata.uid": true, "status": true,
}

// changedPaths lists the field paths that differ between two objects, sorted and bounded.
func changedPaths(before, after map[string]any) ([]string, bool) {
	var paths []string
	var walk func(prefix string, left, right any)
	walk = func(prefix string, left, right any) {
		if ignoredPaths[prefix] {
			return
		}
		leftMap, leftOK := left.(map[string]any)
		rightMap, rightOK := right.(map[string]any)
		if leftOK && rightOK {
			keys := map[string]bool{}
			for key := range leftMap {
				keys[key] = true
			}
			for key := range rightMap {
				keys[key] = true
			}
			for key := range keys {
				path := key
				if prefix != "" {
					path = prefix + "." + key
				}
				walk(path, leftMap[key], rightMap[key])
			}
			return
		}
		if reflect.DeepEqual(left, right) {
			return
		}
		switch {
		case left == nil:
			paths = append(paths, "+ "+prefix)
		case right == nil:
			paths = append(paths, "- "+prefix)
		default:
			paths = append(paths, "~ "+prefix)
		}
	}
	walk("", before, after)
	sort.Slice(paths, func(i, j int) bool { return paths[i][2:] < paths[j][2:] })
	if len(paths) > maxChangedPaths {
		return paths[:maxChangedPaths], true
	}
	return paths, false
}

// conflictError turns a server-side apply conflict into an error the viewer can answer with force.
func conflictError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusConflict || len(apiErr.Causes) == 0 {
		return nil
	}
	detail := KubeConflictDetail{Kind: ConflictKind}
	for _, cause := range apiErr.Causes {
		if cause.Type == metav1.CauseTypeFieldManagerConflict {
			detail.Conflicts = append(detail.Conflicts, KubeFieldConflict{Field: cause.Field, Message: cause.Message})
		}
	}
	if len(detail.Conflicts) == 0 {
		return nil
	}
	return ipc.WrapError(ipc.Code("conflict"), msg.T("Other field managers own fields this change sets; apply with force to take them over"), err).WithDetail(detail)
}

// manifestDocument is one object of a create-from-YAML call.
type manifestDocument struct {
	object   map[string]any
	resource KubeResource
	// namespace is where the object is created; empty for a cluster-scoped kind.
	namespace string
	err       error
}

// splitManifest reads the objects of a multi-document YAML (or JSON) text; a List expands to its items.
func splitManifest(text string) ([]map[string]any, error) {
	if len(text) > maxManifestBytes {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The YAML is too large"))
	}
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(text)))
	var objects []map[string]any
	for {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ipc.BadParam(msg.Errorf("The YAML cannot be read: %w", err))
		}
		if len(bytes.TrimSpace(document)) == 0 {
			continue
		}
		var object map[string]any
		if err := yaml.Unmarshal(document, &object); err != nil {
			return nil, ipc.BadParam(msg.Errorf("Document %d cannot be read: %w", len(objects)+1, err))
		}
		if object == nil {
			continue
		}
		if kind, _ := object["kind"].(string); kind == "List" || strings.HasSuffix(kind, "List") && object["items"] != nil {
			items, _ := object["items"].([]any)
			for _, item := range items {
				if itemObject, ok := item.(map[string]any); ok {
					objects = append(objects, itemObject)
				}
			}
		} else {
			objects = append(objects, object)
		}
		if len(objects) > maxManifestDocuments {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The YAML holds more than %d objects", maxManifestDocuments))
		}
	}
	if len(objects) == 0 {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The YAML is empty"))
	}
	return objects, nil
}

// kindResources caches the resources of a group version by kind for create-from-YAML, which may name any version
// and kinds discovery does not list.
type kindResources struct {
	mu    sync.Mutex
	cache map[string]map[string]KubeResource
}

func (c *client) resourceForKind(ctx context.Context, apiVersion, kind string) (KubeResource, error) {
	group, version, found := strings.Cut(apiVersion, "/")
	if !found {
		group, version = "", apiVersion
	}
	if version == "" || kind == "" {
		return KubeResource{}, ipc.NewError(ipc.CodeBadParam, msg.T("Every document needs apiVersion and kind"))
	}
	c.kinds.mu.Lock()
	byKind, cached := c.kinds.cache[apiVersion]
	c.kinds.mu.Unlock()
	if !cached {
		path := "/apis/" + url.PathEscape(group) + "/" + url.PathEscape(version)
		if group == "" {
			path = "/api/" + url.PathEscape(version)
		}
		var list metav1.APIResourceList
		if err := c.getJSON(ctx, path, nil, &list); err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound {
				return KubeResource{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The cluster does not serve %s", apiVersion))
			}
			return KubeResource{}, err
		}
		byKind = map[string]KubeResource{}
		for _, item := range list.APIResources {
			if strings.Contains(item.Name, "/") {
				continue
			}
			byKind[item.Kind] = KubeResource{Group: group, Version: version, Resource: item.Name, Kind: item.Kind, Namespaced: item.Namespaced, Verbs: item.Verbs}
		}
		c.kinds.mu.Lock()
		if c.kinds.cache == nil {
			c.kinds.cache = map[string]map[string]KubeResource{}
		}
		c.kinds.cache[apiVersion] = byKind
		c.kinds.mu.Unlock()
	}
	resource, ok := byKind[kind]
	if !ok {
		return KubeResource{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The cluster does not serve the kind %s in %s", kind, apiVersion))
	}
	return resource, nil
}

// prepareCreate resolves the kind and namespace of every document; a document error is kept on the document.
func (c *client) prepareCreate(ctx context.Context, objects []map[string]any, namespace string) []manifestDocument {
	documents := make([]manifestDocument, len(objects))
	for index, object := range objects {
		documents[index] = c.prepareDocument(ctx, object, namespace)
	}
	return documents
}

func (c *client) prepareDocument(ctx context.Context, object map[string]any, namespace string) manifestDocument {
	document := manifestDocument{object: object}
	document.resource, document.err = c.resourceForKind(ctx, stringField(object, "apiVersion"), stringField(object, "kind"))
	if document.err == nil && stringField(object, "metadata", "name") == "" && stringField(object, "metadata", "generateName") == "" {
		document.err = ipc.NewError(ipc.CodeBadParam, msg.T("Every document needs metadata.name or metadata.generateName"))
	}
	if document.err == nil && document.resource.Namespaced {
		own := stringField(object, "metadata", "namespace")
		switch {
		case own == "":
			if namespace == "" {
				document.err = ipc.NewError(ipc.CodeBadParam, msg.T("Choose a namespace for the namespaced objects"))
			}
			document.namespace = namespace
		case namespace != "" && own != namespace:
			document.err = ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The document's namespace %s differs from the selected namespace %s", own, namespace))
		default:
			document.namespace = own
		}
		if document.err == nil {
			document.err = checkNamespace(document.namespace)
		}
		if metadata, ok := object["metadata"].(map[string]any); ok && document.err == nil {
			metadata["namespace"] = document.namespace
		}
	}
	return document
}

// crdServeTimeout bounds the wait for the API server to serve the kind of a custom resource definition created
// earlier in the same YAML. Tests shorten it.
var crdServeTimeout = 15 * time.Second

// prepareServed prepares a document whose kind a custom resource definition created earlier in the same YAML may
// define: the API server serves a new kind shortly after the definition is created, so the lookup is repeated
// without the cached discovery until it is served or the wait ends.
func (c *client) prepareServed(ctx context.Context, object map[string]any, namespace string, definedHere bool) manifestDocument {
	document := c.prepareDocument(ctx, object, namespace)
	if !definedHere {
		return document
	}
	deadline := time.Now().Add(crdServeTimeout)
	for notFound(document.err) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return document
		case <-time.After(crdServeTimeout / 30):
		}
		c.forgetKinds(stringField(object, "apiVersion"))
		document = c.prepareDocument(ctx, object, namespace)
	}
	return document
}

func (c *client) forgetKinds(apiVersion string) {
	c.kinds.mu.Lock()
	delete(c.kinds.cache, apiVersion)
	c.kinds.mu.Unlock()
}

func notFound(err error) bool {
	var ipcErr *ipc.Error
	if errors.As(IPCError(err), &ipcErr) && ipcErr.Code == ipc.CodeNotFound {
		return true
	}
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound
}

// createsDependency reports whether a document creates what later documents may need before they validate: a
// namespace or a custom resource definition.
func createsDependency(object map[string]any) bool {
	apiVersion, kind := stringField(object, "apiVersion"), stringField(object, "kind")
	return (apiVersion == "v1" && kind == "Namespace") ||
		(strings.HasPrefix(apiVersion, "apiextensions.k8s.io/") && kind == "CustomResourceDefinition")
}

func (c *client) createObject(ctx context.Context, document manifestDocument, dryRun bool) (map[string]any, error) {
	body, err := json.Marshal(document.object)
	if err != nil {
		return nil, err
	}
	path := resourcePath(document.resource.ref(), document.resource.Namespaced, document.namespace, "", "")
	data, err := c.do(ctx, request{method: http.MethodPost, path: path, query: applyQuery(dryRun, false), body: body, contentType: acceptJSON})
	if err != nil {
		return nil, err
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		return nil, err
	}
	return created, nil
}

// createInOrder validates and creates the documents one at a time, each after the ones before it, and stops at the
// first failure; the documents after it are not created.
func (c *client) createInOrder(ctx context.Context, objects []map[string]any, namespace string) (KubeCreateResult, createFailures) {
	result := KubeCreateResult{Items: make([]KubeCreateItem, len(objects))}
	definedHere := false
	for index, object := range objects {
		document := c.prepareServed(ctx, object, namespace, definedHere)
		item := describeDocument(index, document)
		var created map[string]any
		if document.err == nil {
			_, document.err = c.createObject(ctx, document, true)
		}
		if document.err == nil {
			created, document.err = c.createObject(ctx, document, false)
		}
		if document.err != nil {
			item.Error = itemError(document.err)
			result.Items[index] = item
			result.Failed = true
			for rest := index + 1; rest < len(objects); rest++ {
				skipped := describeDocument(rest, manifestDocument{object: objects[rest]})
				skipped.Error = msg.T("Not created: an earlier document failed")
				result.Items[rest] = skipped
			}
			return result, createFailures{documentFailure(index, object, document.err)}
		}
		item.Created = true
		if name := stringField(created, "metadata", "name"); name != "" {
			item.Name = name
		}
		result.Items[index] = item
		if createsDependency(object) && stringField(object, "kind") == "CustomResourceDefinition" {
			definedHere = true
		}
	}
	return result, nil
}

// itemError is the text shown for a failed document.
func itemError(err error) string {
	if normalized := ipc.NormalizeError(IPCError(err)); normalized != nil {
		return normalized.Message
	}
	return err.Error()
}

func describeDocument(index int, document manifestDocument) KubeCreateItem {
	name := stringField(document.object, "metadata", "name")
	if name == "" {
		name = stringField(document.object, "metadata", "generateName")
	}
	return KubeCreateItem{Index: index, Kind: stringField(document.object, "kind"), Namespace: document.namespace, Name: name}
}

// objectList names the objects of a create call for the guard and the audit log.
func objectList(documents []manifestDocument) []string {
	names := make([]string, 0, len(documents))
	for index, document := range documents {
		item := describeDocument(index, document)
		names = append(names, fmt.Sprintf("%s %s", item.Kind, strings.TrimPrefix(item.Namespace+"/"+item.Name, "/")))
	}
	return names
}

// EditYAML reads an object for editing: without its managed fields and status.
func (s *Service) EditYAML(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name string) (string, error) {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return "", err
	}
	_, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return "", err
	}
	text, err := c.editYAML(ctx, resource, namespace, name)
	return text, IPCError(err)
}

// applyError maps an apply failure; a field manager conflict carries the conflicting fields.
func applyError(err error) error {
	if conflict := conflictError(err); conflict != nil {
		return conflict
	}
	return IPCError(err)
}

// Apply changes an object to the edited YAML. A dry run returns the changed fields and needs no confirmation;
// a real apply passes the production guard and is audited. original is the YAML the editor opened, used by the
// merge patch fallback.
func (s *Service) Apply(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name, original, edited string, dryRun, force bool, confirmation json.RawMessage) (KubeApplyResult, error) {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return KubeApplyResult{}, err
	}
	asset, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return KubeApplyResult{}, err
	}
	// The digest binds the change to the text it was edited from, for the review, the production confirmation
	// and the audit row.
	digest := manifestDigest(ref.Group, ref.Version, ref.Resource, namespace, name, original, edited)
	review := applyReview{owner: ipc.OwnerID(ctx), asset: asset.ID, digest: digest}
	if dryRun {
		stored, method, err := c.apply(ctx, resource, namespace, name, original, edited, true, force)
		if err != nil {
			err = applyError(err)
			if isConflict(err) {
				s.recordReview(review, true)
			}
			return KubeApplyResult{}, err
		}
		var live map[string]any
		if err := c.getJSON(ctx, resourcePath(resource.ref(), resource.Namespaced, namespace, name, ""), nil, &live); err != nil {
			return KubeApplyResult{}, IPCError(err)
		}
		changes, truncated := changedPaths(editable(live), editable(stored))
		s.recordReview(review, false)
		return KubeApplyResult{DryRun: true, Method: method, Changes: changes, Truncated: truncated}, nil
	}
	// A change is applied only after this client reviewed it with a dry run, and taken over by force only after
	// the cluster reported the conflict.
	if !s.reviewed(review, force) {
		if force {
			return KubeApplyResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("Apply with force only after the cluster reports a conflict for this change; review it again"))
		}
		return KubeApplyResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("Review this change with a dry run before applying it"))
	}
	operation := Operation{Kind: OperationApply, Resource: ref, Namespace: namespace, Name: name, Manifest: digest, Force: force}
	if s.guard != nil {
		if err := s.guard(ctx, asset, operation, confirmation); err != nil {
			return KubeApplyResult{}, err
		}
	}
	_, method, err := c.apply(ctx, resource, namespace, name, original, edited, false, force)
	s.audit(ctx, asset, operation, err)
	if err != nil {
		err = applyError(err)
		if isConflict(err) {
			s.recordReview(review, true)
		}
		return KubeApplyResult{}, err
	}
	return KubeApplyResult{Method: method, Changes: []string{}}, nil
}

// reviewWindow is how long a dry run or a reported conflict lets the same change be applied.
const reviewWindow = 10 * time.Minute

// applyReview names one change of one owner on one cluster.
type applyReview struct {
	owner, asset, digest string
	conflict             bool
}

func isConflict(err error) bool {
	var ipcErr *ipc.Error
	return errors.As(err, &ipcErr) && ipcErr.Code == ipc.Code("conflict")
}

// maxReviews bounds the recorded reviews; the oldest go first.
const maxReviews = 1024

func (s *Service) recordReview(review applyReview, conflict bool) {
	review.conflict = conflict
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reviews == nil {
		s.reviews = map[applyReview]time.Time{}
	}
	s.pruneReviews(now)
	if _, known := s.reviews[review]; !known && len(s.reviews) >= maxReviews {
		var oldest applyReview
		var oldestAt time.Time
		for key, at := range s.reviews {
			if oldestAt.IsZero() || at.Before(oldestAt) {
				oldest, oldestAt = key, at
			}
		}
		delete(s.reviews, oldest)
	}
	s.reviews[review] = now
}

func (s *Service) reviewed(review applyReview, conflict bool) bool {
	review.conflict = conflict
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneReviews(now)
	_, ok := s.reviews[review]
	return ok
}

// pruneReviews drops the reviews older than the window; the caller holds s.mu.
func (s *Service) pruneReviews(now time.Time) {
	for key, at := range s.reviews {
		if now.Sub(at) > reviewWindow {
			delete(s.reviews, key)
		}
	}
}

// Create creates the objects of a multi-document YAML in a namespace. Every document is dry-run first; when one
// fails nothing is created. A real create passes the production guard and is audited once for the whole set.
func (s *Service) Create(ctx context.Context, assetID, namespace, text string, dryRun bool, confirmation json.RawMessage) (KubeCreateResult, error) {
	if err := checkNamespace(namespace); err != nil {
		return KubeCreateResult{}, err
	}
	asset, c, err := s.connect(ctx, assetID)
	if err != nil {
		return KubeCreateResult{}, err
	}
	objects, err := splitManifest(text)
	if err != nil {
		return KubeCreateResult{}, err
	}
	documents := c.prepareCreate(ctx, objects, namespace)
	// A YAML that creates a namespace or a custom resource definition is created in document order: its later
	// documents may only validate once those exist, so their missing namespace or kind does not fail the check.
	firstDependency := -1
	for index, object := range objects {
		if createsDependency(object) {
			firstDependency = index
			break
		}
	}
	result := KubeCreateResult{DryRun: true, Items: make([]KubeCreateItem, len(documents))}
	for index, document := range documents {
		item := describeDocument(index, document)
		if document.err == nil {
			_, document.err = c.createObject(ctx, document, true)
		}
		switch {
		case document.err == nil:
		case firstDependency >= 0 && index > firstDependency && notFound(document.err):
			item.Error = itemError(document.err)
			item.Deferred = true
		default:
			item.Error = itemError(document.err)
			result.Failed = true
		}
		result.Items[index] = item
	}
	if dryRun || result.Failed {
		return result, nil
	}
	operation := Operation{Kind: OperationCreate, Namespace: namespace, Name: fmt.Sprintf("%d objects", len(documents)), Manifest: manifestDigest(namespace, text), Objects: objectList(documents)}
	if s.guard != nil {
		if err := s.guard(ctx, asset, operation, confirmation); err != nil {
			return KubeCreateResult{}, err
		}
	}
	if firstDependency >= 0 {
		var failed createFailures
		result, failed = c.createInOrder(ctx, objects, namespace)
		var failure error
		if len(failed) > 0 {
			failure = failed
		}
		s.audit(ctx, asset, operation, failure)
		return result, nil
	}
	result.DryRun = false
	var failures createFailures
	for index, document := range documents {
		created, err := c.createObject(ctx, document, false)
		item := result.Items[index]
		if err != nil {
			item.Error = itemError(err)
			result.Failed = true
			failures = append(failures, documentFailure(index, document.object, err))
		} else {
			item.Created = true
			if name := stringField(created, "metadata", "name"); name != "" {
				item.Name = name
			}
		}
		result.Items[index] = item
	}
	var failure error
	if len(failures) > 0 {
		failure = failures
	}
	s.audit(ctx, asset, operation, failure)
	return result, nil
}
