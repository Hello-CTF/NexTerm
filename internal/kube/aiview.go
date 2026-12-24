package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

// Read views for the AI assistant's read-only tools. They return plain text with the same credentials and RBAC as
// the cluster tab; Secret values and the last-applied configuration (which repeats them) never leave this file.
const (
	AIListDefaultLimit   = 100
	AIListMaxLimit       = 500
	AILogDefaultTail     = 200
	AILogMaxTail         = 5000
	AIEventsDefaultLimit = 50
	AIEventsMaxLimit     = 200
	// aiLogMaxBytes is the limitBytes of one log read; the API server stops there.
	aiLogMaxBytes = 256 << 10
	// aiTextMaxBytes bounds every rendered view.
	aiTextMaxBytes = 256 << 10
	// aiAnnotationMaxBytes clips annotation values in descriptions.
	aiAnnotationMaxBytes = 200
	aiDescribeEvents     = 10

	redactedValue = "<redacted>"
	// LastAppliedAnnotation holds the whole object as last applied by kubectl, Secret data included.
	LastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"
)

// AIListQuery selects the objects of kube_list.
type AIListQuery struct {
	Kind          string
	Namespace     string
	AllNamespaces bool
	LabelSelector string
	Limit         int
}

// AIObjectQuery names one object.
type AIObjectQuery struct {
	Kind      string
	Namespace string
	Name      string
}

// AILogQuery selects the log lines of kube_logs.
type AILogQuery struct {
	Namespace    string
	Pod          string
	Container    string
	TailLines    int64
	SinceSeconds int64
	Previous     bool
}

// AIEventsQuery selects events: of one object when Name is set, otherwise of a namespace (or all of them).
type AIEventsQuery struct {
	Kind          string
	Namespace     string
	AllNamespaces bool
	Name          string
	WarningsOnly  bool
	Limit         int
}

// resolveKind finds a discovered resource kind by its kind, plural, singular or short name, optionally qualified
// by its group ("deployments.apps"). The core group wins over others; other ties are reported as ambiguous.
func (c *client) resolveKind(ctx context.Context, kind string) (KubeResource, error) {
	wanted := strings.ToLower(strings.TrimSpace(kind))
	if wanted == "" {
		return KubeResource{}, ipc.NewError(ipc.CodeBadParam, msg.T("The Kubernetes kind cannot be empty"))
	}
	name, group, qualified := strings.Cut(wanted, ".")
	for attempt := 0; attempt < 2; attempt++ {
		info, err := c.discover(ctx, attempt > 0)
		if err != nil {
			return KubeResource{}, err
		}
		var matches []KubeResource
		for _, resource := range info.Resources {
			if qualified && resource.Group != group {
				continue
			}
			if kindMatches(resource, name) {
				matches = append(matches, resource)
			}
		}
		if len(matches) == 0 {
			continue
		}
		for _, match := range matches {
			if match.Group == "" {
				return match, nil
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		options := make([]string, 0, len(matches))
		for _, match := range matches {
			options = append(options, match.Resource+"."+match.Group)
		}
		sort.Strings(options)
		return KubeResource{}, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The Kubernetes kind %s is served by several API groups; name one of: %s", kind, strings.Join(options, ", ")))
	}
	return KubeResource{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The cluster does not serve a listable kind named %s", kind))
}

func kindMatches(resource KubeResource, name string) bool {
	if strings.ToLower(resource.Kind) == name || resource.Resource == name {
		return true
	}
	for _, short := range resource.ShortNames {
		if strings.ToLower(short) == name {
			return true
		}
	}
	return false
}

// aiConnect connects for an AI read; the cluster asset must allow it. The setting is read from the stored asset
// on every call, so turning it off applies at once. A
// cluster nobody has connected to here is refused in a conversation too: the setting may have arrived with its row.
func (s *Service) aiConnect(ctx context.Context, assetID string) (Asset, *client, error) {
	if s.resolver == nil {
		return Asset{}, nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes clusters are not available here"))
	}
	asset, err := s.resolver.ResolveKubeAsset(ctx, assetID)
	if err != nil {
		return Asset{}, nil, err
	}
	if !asset.Options.AIRead {
		return Asset{}, nil, ipc.NewError(ipc.CodeForbidden, msg.Sprintf("The AI assistant may not read the cluster %s. To allow it, edit the cluster asset and turn on \"Allow the AI assistant to read this cluster\".", asset.Name))
	}
	allowed, c, err := s.connectTo(ctx, asset, false)
	if detail, refused := store.ConnectionUnconfirmedOf(err); refused {
		return Asset{}, nil, ipc.NewError(ipc.CodeConnectionUnconfirmed, msg.Sprintf("Nobody has connected to the cluster \"%s\" (%s) here with its present settings. Connect to it once by hand; after that the AI assistant may read it", asset.Name, clusterAddress(asset))).WithDetail(detail)
	}
	return allowed, c, err
}

// clusterAddress names the API server for a message; a kubeconfig names its own.
func clusterAddress(asset Asset) string {
	if asset.AuthKind != AuthKubeconfig {
		server, err := ServerURL(asset)
		// The host field is free text: what is neither a host name nor an IP address may hold a login.
		if err != nil || strings.ContainsAny(asset.Host, "@?#:") && net.ParseIP(strings.TrimSpace(asset.Host)) == nil {
			return msg.T("Unknown")
		}
		return server
	}
	document, err := clientcmd.Load([]byte(asset.Secret))
	if err != nil {
		return "kubeconfig"
	}
	name := asset.Options.Context
	if name == "" {
		name = document.CurrentContext
	}
	if selected := document.Contexts[name]; selected != nil && document.Clusters[selected.Cluster] != nil {
		if server, err := url.Parse(document.Clusters[selected.Cluster].Server); err == nil && server.Host != "" {
			return (&url.URL{Scheme: server.Scheme, Host: server.Host, Path: server.Path}).String()
		}
	}
	return "kubeconfig"
}

// aiTarget connects to the cluster and resolves the kind and the effective namespace of a read.
func (s *Service) aiTarget(ctx context.Context, assetID, kind, namespace string, all bool) (*client, KubeResource, string, error) {
	asset, c, err := s.aiConnect(ctx, assetID)
	if err != nil {
		return nil, KubeResource{}, "", err
	}
	resource, err := c.resolveKind(ctx, kind)
	if err != nil {
		return nil, KubeResource{}, "", IPCError(err)
	}
	namespace = aiNamespace(asset, resource.Namespaced, namespace, all)
	if err := checkNamespace(namespace); err != nil {
		return nil, KubeResource{}, "", err
	}
	return c, resource, namespace, nil
}

// aiNamespace is the namespace a read uses: none for cluster-scoped kinds and for all namespaces, else the given
// one or the cluster asset's default.
func aiNamespace(asset Asset, namespaced bool, namespace string, all bool) string {
	if !namespaced || all {
		return ""
	}
	if namespace = strings.TrimSpace(namespace); namespace != "" {
		return namespace
	}
	if asset.Options.Namespace != "" {
		return asset.Options.Namespace
	}
	return "default"
}

// AIList prints a kind as kubectl get does, from the server-side Table.
func (s *Service) AIList(ctx context.Context, assetID string, query AIListQuery) (string, error) {
	if query.Limit == 0 {
		query.Limit = AIListDefaultLimit
	}
	if query.Limit < 1 || query.Limit > AIListMaxLimit {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("limit must be between 1 and %d", AIListMaxLimit))
	}
	c, resource, namespace, err := s.aiTarget(ctx, assetID, query.Kind, query.Namespace, query.AllNamespaces)
	if err != nil {
		return "", err
	}
	table, err := c.list(ctx, resource, namespace, strings.TrimSpace(query.LabelSelector))
	if err != nil {
		return "", IPCError(err)
	}
	scope := resourceLabel(resource)
	if resource.Namespaced {
		if namespace == "" {
			scope += " in all namespaces"
		} else {
			scope += " in namespace " + namespace
		}
	}
	if len(table.Rows) == 0 {
		switch {
		case !resource.Namespaced:
			return msg.Sprintf("No %s found", resourceLabel(resource)), nil
		case namespace == "":
			return msg.Sprintf("No %s found in any namespace", resourceLabel(resource)), nil
		default:
			return msg.Sprintf("No %s found in namespace %s", resourceLabel(resource), namespace), nil
		}
	}
	columns := make([]int, 0, len(table.Columns))
	for index, column := range table.Columns {
		if column.Priority == 0 {
			columns = append(columns, index)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s:\n", scope)
	writer := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
	header := make([]string, 0, len(columns)+1)
	showNamespace := resource.Namespaced && namespace == ""
	if showNamespace {
		header = append(header, "NAMESPACE")
	}
	for _, index := range columns {
		header = append(header, strings.ToUpper(table.Columns[index].Name))
	}
	fmt.Fprintln(writer, strings.Join(header, "\t"))
	shown := min(len(table.Rows), query.Limit)
	for _, row := range table.Rows[:shown] {
		cells := make([]string, 0, len(header))
		if showNamespace {
			cells = append(cells, row.Namespace)
		}
		for _, index := range columns {
			cell := ""
			if index < len(row.Cells) {
				cell = cellText(row.Cells[index])
			}
			cells = append(cells, cell)
		}
		fmt.Fprintln(writer, strings.Join(cells, "\t"))
	}
	_ = writer.Flush()
	if shown < len(table.Rows) || table.Truncated {
		total := strconv.Itoa(len(table.Rows))
		if table.Truncated {
			total = "more than " + total
		}
		fmt.Fprintf(&out, "[showing %d of %s; narrow with namespace or label_selector, or raise limit]\n", shown, total)
	}
	return clipText(out.String()), nil
}

func resourceLabel(resource KubeResource) string {
	if resource.Group == "" {
		return resource.Resource
	}
	return resource.Resource + "." + resource.Group
}

func cellText(value any) string {
	switch typed := value.(type) {
	case nil:
		return "<none>"
	case string:
		return strings.ReplaceAll(typed, "\n", " ")
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(typed)
	default:
		data, _ := json.Marshal(typed)
		return string(data)
	}
}

// aiObject reads one object without managed fields and with Secret values redacted.
func (c *client) aiObject(ctx context.Context, resource KubeResource, namespace, name string) (map[string]any, error) {
	if err := checkObject(resource.Resource, namespace, name); err != nil {
		return nil, err
	}
	var object map[string]any
	if err := c.getJSON(ctx, resourcePath(resource.ref(), resource.Namespaced, namespace, name, ""), nil, &object); err != nil {
		return nil, err
	}
	RedactObject(resource.ref(), object)
	return object, nil
}

// AIGet prints one object as YAML with Secret values redacted.
func (s *Service) AIGet(ctx context.Context, assetID string, query AIObjectQuery) (string, error) {
	c, resource, namespace, err := s.aiTarget(ctx, assetID, query.Kind, query.Namespace, false)
	if err != nil {
		return "", err
	}
	object, err := c.aiObject(ctx, resource, namespace, query.Name)
	if err != nil {
		return "", IPCError(err)
	}
	data, err := yaml.Marshal(object)
	if err != nil {
		return "", err
	}
	return clipText(string(data)), nil
}

// AILogs reads the last lines of a container's log; the API server stops at aiLogMaxBytes.
func (s *Service) AILogs(ctx context.Context, assetID string, query AILogQuery) (string, error) {
	if query.TailLines == 0 {
		query.TailLines = AILogDefaultTail
	}
	if query.TailLines < 1 || query.TailLines > AILogMaxTail {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("tail_lines must be between 1 and %d", AILogMaxTail))
	}
	if query.SinceSeconds < 0 {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("since_seconds cannot be negative"))
	}
	if strings.TrimSpace(query.Pod) == "" {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The pod name cannot be empty"))
	}
	asset, c, err := s.aiConnect(ctx, assetID)
	if err != nil {
		return "", err
	}
	namespace := aiNamespace(asset, true, query.Namespace, false)
	if err := checkObject("pods", namespace, query.Pod); err != nil {
		return "", err
	}
	if err := checkContainer(query.Container); err != nil {
		return "", err
	}
	values := url.Values{"tailLines": {strconv.FormatInt(query.TailLines, 10)}, "limitBytes": {strconv.Itoa(aiLogMaxBytes)}}
	if query.Container != "" {
		values.Set("container", query.Container)
	}
	if query.SinceSeconds > 0 {
		values.Set("sinceSeconds", strconv.FormatInt(query.SinceSeconds, 10))
	}
	if query.Previous {
		values.Set("previous", "true")
	}
	readCtx, cancel, err := c.requestContext(ctx)
	if err != nil {
		return "", IPCError(err)
	}
	defer cancel()
	response, err := c.open(readCtx, request{method: http.MethodGet, path: resourcePath(podsRef, true, namespace, query.Pod, "log"), query: values, accept: "*/*"})
	if err != nil {
		return "", IPCError(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, aiLogMaxBytes+1))
	if err != nil && !errors.Is(err, io.EOF) {
		return "", IPCError(err)
	}
	truncated := len(data) > aiLogMaxBytes
	if truncated {
		data = data[:aiLogMaxBytes]
	}
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	if truncated {
		text += "\n[the log was cut at 256 KiB; lower tail_lines or set since_seconds]\n"
	}
	return text, nil
}

type aiEventList struct {
	Items []struct {
		Type           string `json:"type"`
		Reason         string `json:"reason"`
		Message        string `json:"message"`
		Count          int64  `json:"count"`
		LastTimestamp  string `json:"lastTimestamp"`
		EventTime      string `json:"eventTime"`
		FirstTimestamp string `json:"firstTimestamp"`
		Metadata       struct {
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		InvolvedObject struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"involvedObject"`
	} `json:"items"`
}

type aiEvent struct {
	KubeEvent
	Namespace string
	Object    string
}

func (c *client) aiEvents(ctx context.Context, namespace, fieldSelector string) ([]aiEvent, error) {
	query := url.Values{}
	if fieldSelector != "" {
		query.Set("fieldSelector", fieldSelector)
	}
	path := "/api/v1/events"
	if namespace != "" {
		path = "/api/v1/namespaces/" + url.PathEscape(namespace) + "/events"
	}
	var list aiEventList
	if err := c.getJSON(ctx, path, query, &list); err != nil {
		return nil, err
	}
	events := make([]aiEvent, 0, len(list.Items))
	for _, item := range list.Items {
		last := item.LastTimestamp
		for _, candidate := range []string{item.EventTime, item.FirstTimestamp} {
			if last == "" {
				last = candidate
			}
		}
		count := max(item.Count, 1)
		events = append(events, aiEvent{
			KubeEvent: KubeEvent{Type: item.Type, Reason: item.Reason, Message: item.Message, Count: count, Last: last},
			Namespace: item.Metadata.Namespace, Object: item.InvolvedObject.Kind + "/" + item.InvolvedObject.Name,
		})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Last > events[j].Last })
	return events, nil
}

func objectUID(object map[string]any) string {
	metadata, _ := object["metadata"].(map[string]any)
	uid, _ := metadata["uid"].(string)
	return uid
}

// AIEvents prints events, newest first: of one object, or of a namespace (all namespaces when asked).
func (s *Service) AIEvents(ctx context.Context, assetID string, query AIEventsQuery) (string, error) {
	if query.Limit == 0 {
		query.Limit = AIEventsDefaultLimit
	}
	if query.Limit < 1 || query.Limit > AIEventsMaxLimit {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("limit must be between 1 and %d", AIEventsMaxLimit))
	}
	var (
		events []aiEvent
		scope  string
		empty  string
	)
	if strings.TrimSpace(query.Name) != "" {
		c, resource, namespace, err := s.aiTarget(ctx, assetID, query.Kind, query.Namespace, false)
		if err != nil {
			return "", err
		}
		object, err := c.aiObject(ctx, resource, namespace, query.Name)
		if err != nil {
			return "", IPCError(err)
		}
		if events, err = c.aiEvents(ctx, namespace, "involvedObject.uid="+objectUID(object)); err != nil {
			return "", IPCError(err)
		}
		scope = resource.Kind + " " + query.Name
		empty = msg.Sprintf("No events for %s %s", resource.Kind, query.Name)
	} else {
		asset, c, err := s.aiConnect(ctx, assetID)
		if err != nil {
			return "", err
		}
		namespace := aiNamespace(asset, true, query.Namespace, query.AllNamespaces)
		if err := checkNamespace(namespace); err != nil {
			return "", err
		}
		selector := ""
		if query.WarningsOnly {
			selector = "type=Warning"
		}
		if events, err = c.aiEvents(ctx, namespace, selector); err != nil {
			return "", IPCError(err)
		}
		scope = "namespace " + namespace
		empty = msg.Sprintf("No events in namespace %s", namespace)
		if namespace == "" {
			scope = "all namespaces"
			empty = msg.T("No events in any namespace")
		}
	}
	if query.WarningsOnly {
		kept := events[:0]
		for _, event := range events {
			if event.Type == "Warning" {
				kept = append(kept, event)
			}
		}
		events = kept
	}
	if len(events) == 0 {
		return empty, nil
	}
	return clipText(renderEvents(scope, events, query.Limit, strings.TrimSpace(query.Name) == "")), nil
}

func renderEvents(scope string, events []aiEvent, limit int, showObject bool) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Events for %s (newest first):\n", scope)
	writer := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
	if showObject {
		fmt.Fprintln(writer, "LAST\tTYPE\tREASON\tOBJECT\tCOUNT\tMESSAGE")
	} else {
		fmt.Fprintln(writer, "LAST\tTYPE\tREASON\tCOUNT\tMESSAGE")
	}
	shown := min(len(events), limit)
	for _, event := range events[:shown] {
		message := strings.ReplaceAll(event.Message, "\n", " ")
		if showObject {
			object := event.Object
			if event.Namespace != "" {
				object = event.Namespace + "/" + object
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%d\t%s\n", event.Last, event.Type, event.Reason, object, event.Count, message)
		} else {
			fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%s\n", event.Last, event.Type, event.Reason, event.Count, message)
		}
	}
	_ = writer.Flush()
	if shown < len(events) {
		fmt.Fprintf(&out, "[showing the newest %d of %d events]\n", shown, len(events))
	}
	return out.String()
}

// AIDescribe prints a kubectl-describe-like summary: identity, labels, annotations, owners, the spec fields that
// matter for troubleshooting, containers and images, status and conditions, and recent events.
func (s *Service) AIDescribe(ctx context.Context, assetID string, query AIObjectQuery) (string, error) {
	c, resource, namespace, err := s.aiTarget(ctx, assetID, query.Kind, query.Namespace, false)
	if err != nil {
		return "", err
	}
	object, err := c.aiObject(ctx, resource, namespace, query.Name)
	if err != nil {
		return "", IPCError(err)
	}
	var out strings.Builder
	describeObject(&out, resource, object, time.Now())
	if uid := objectUID(object); uid != "" {
		events, err := c.aiEvents(ctx, namespace, "involvedObject.uid="+uid)
		switch {
		case err != nil:
			fmt.Fprintf(&out, "Events: unavailable (%s)\n", ipc.NormalizeError(IPCError(err)).Message)
		case len(events) == 0:
			out.WriteString("Events: none\n")
		default:
			out.WriteString(renderEvents(resource.Kind+" "+query.Name, events, aiDescribeEvents, false))
		}
	}
	return clipText(out.String()), nil
}

func describeObject(out *strings.Builder, resource KubeResource, object map[string]any, now time.Time) {
	metadata, _ := object["metadata"].(map[string]any)
	line := func(label string, value any) {
		if text := scalarText(value); text != "" {
			fmt.Fprintf(out, "%s: %s\n", label, text)
		}
	}
	apiVersion, _ := object["apiVersion"].(string)
	line("Kind", fmt.Sprintf("%s (%s)", resource.Kind, apiVersion))
	line("Name", metadata["name"])
	line("Namespace", metadata["namespace"])
	if created, _ := metadata["creationTimestamp"].(string); created != "" {
		if at, err := time.Parse(time.RFC3339, created); err == nil {
			created += " (age " + shortDuration(now.Sub(at)) + ")"
		}
		line("Created", created)
	}
	line("Deleting since", metadata["deletionTimestamp"])
	writeMap(out, "Labels", metadata["labels"], 0)
	writeMap(out, "Annotations", metadata["annotations"], aiAnnotationMaxBytes)
	if owners, ok := metadata["ownerReferences"].([]any); ok && len(owners) > 0 {
		names := make([]string, 0, len(owners))
		for _, owner := range owners {
			if entry, ok := owner.(map[string]any); ok {
				names = append(names, scalarText(entry["kind"])+"/"+scalarText(entry["name"]))
			}
		}
		line("Controlled by", strings.Join(names, ", "))
	}

	spec, _ := object["spec"].(map[string]any)
	for _, key := range []string{"type", "replicas", "nodeName", "serviceAccountName", "clusterIP", "externalName", "schedule", "suspend", "restartPolicy", "priorityClassName", "storageClassName", "volumeName"} {
		line("Spec "+key, spec[key])
	}
	if selector, ok := spec["selector"].(map[string]any); ok {
		if labels, ok := selector["matchLabels"]; ok {
			writeMap(out, "Selector", labels, 0)
		} else {
			writeMap(out, "Selector", selector, 0)
		}
	}
	if ports, ok := spec["ports"].([]any); ok {
		for _, port := range ports {
			if entry, ok := port.(map[string]any); ok {
				fmt.Fprintf(out, "Port: %s %s/%s -> %s\n", scalarText(entry["name"]), scalarText(entry["port"]), scalarText(entry["protocol"]), scalarText(entry["targetPort"]))
			}
		}
	}
	if containers := podSpecContainers(spec); len(containers) > 0 {
		out.WriteString("Containers:\n")
		for _, container := range containers {
			fmt.Fprintf(out, "  %s: image %s", scalarText(container["name"]), scalarText(container["image"]))
			if ports, ok := container["ports"].([]any); ok && len(ports) > 0 {
				numbers := make([]string, 0, len(ports))
				for _, port := range ports {
					if entry, ok := port.(map[string]any); ok {
						numbers = append(numbers, scalarText(entry["containerPort"])+"/"+scalarText(entry["protocol"]))
					}
				}
				fmt.Fprintf(out, ", ports %s", strings.Join(numbers, " "))
			}
			out.WriteByte('\n')
		}
	}
	if secretType, ok := object["type"].(string); ok {
		line("Type", secretType)
	}
	for _, field := range []string{"data", "stringData", "binaryData"} {
		if values, ok := object[field].(map[string]any); ok && len(values) > 0 {
			keys := make([]string, 0, len(values))
			for key := range values {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			fmt.Fprintf(out, "%s keys (values not shown): %s\n", field, strings.Join(keys, ", "))
		}
	}

	status, _ := object["status"].(map[string]any)
	for _, key := range []string{"phase", "reason", "message", "podIP", "hostIP", "qosClass", "replicas", "readyReplicas", "availableReplicas", "updatedReplicas", "unavailableReplicas", "currentNumberScheduled", "numberReady", "desiredNumberScheduled", "active", "succeeded", "failed", "lastScheduleTime", "observedGeneration"} {
		line("Status "+key, status[key])
	}
	if balancer, ok := status["loadBalancer"].(map[string]any); ok {
		if ingress, ok := balancer["ingress"].([]any); ok && len(ingress) > 0 {
			data, _ := json.Marshal(ingress)
			line("Load balancer", string(data))
		}
	}
	if conditions, ok := status["conditions"].([]any); ok && len(conditions) > 0 {
		out.WriteString("Conditions:\n")
		for _, condition := range conditions {
			if entry, ok := condition.(map[string]any); ok {
				fmt.Fprintf(out, "  %s=%s", scalarText(entry["type"]), scalarText(entry["status"]))
				if reason := scalarText(entry["reason"]); reason != "" {
					fmt.Fprintf(out, " (%s)", reason)
				}
				if message := scalarText(entry["message"]); message != "" {
					fmt.Fprintf(out, ": %s", message)
				}
				out.WriteByte('\n')
			}
		}
	}
	for _, field := range []string{"initContainerStatuses", "containerStatuses"} {
		statuses, ok := status[field].([]any)
		if !ok || len(statuses) == 0 {
			continue
		}
		fmt.Fprintf(out, "%s:\n", field)
		for _, item := range statuses {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			fmt.Fprintf(out, "  %s: ready=%s restarts=%s state=%s", scalarText(entry["name"]), scalarText(entry["ready"]), scalarText(entry["restartCount"]), containerState(entry["state"]))
			if last := containerState(entry["lastState"]); last != "" {
				fmt.Fprintf(out, " last=%s", last)
			}
			out.WriteByte('\n')
		}
	}
}

// podSpecContainers finds the containers of a pod, a workload's pod template or a cron job's job template.
func podSpecContainers(spec map[string]any) []map[string]any {
	for _, path := range [][]string{{}, {"template", "spec"}, {"jobTemplate", "spec", "template", "spec"}} {
		current := spec
		for _, key := range path {
			current, _ = current[key].(map[string]any)
		}
		if _, ok := current["containers"].([]any); !ok {
			continue
		}
		var result []map[string]any
		for _, field := range []string{"initContainers", "containers"} {
			list, _ := current[field].([]any)
			for _, item := range list {
				if entry, ok := item.(map[string]any); ok {
					result = append(result, entry)
				}
			}
		}
		return result
	}
	return nil
}

func containerState(value any) string {
	state, ok := value.(map[string]any)
	if !ok {
		return ""
	}
	for _, name := range []string{"running", "waiting", "terminated"} {
		detail, ok := state[name].(map[string]any)
		if !ok {
			continue
		}
		parts := []string{name}
		if reason := scalarText(detail["reason"]); reason != "" {
			parts = append(parts, reason)
		}
		if code := scalarText(detail["exitCode"]); code != "" {
			parts = append(parts, "exit "+code)
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func writeMap(out *strings.Builder, label string, value any, clip int) {
	values, ok := value.(map[string]any)
	if !ok || len(values) == 0 {
		return
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fmt.Fprintf(out, "%s:\n", label)
	for _, key := range keys {
		text := strings.ReplaceAll(scalarText(values[key]), "\n", " ")
		if clip > 0 && len(text) > clip {
			text = clipAt(text, clip) + "…"
		}
		fmt.Fprintf(out, "  %s=%s\n", key, text)
	}
}

func scalarText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case map[string]any, []any:
		data, _ := json.Marshal(typed)
		return string(data)
	default:
		return cellText(typed)
	}
}

func clipAt(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size]
}

// clipText bounds a rendered view.
func clipText(text string) string {
	if len(text) <= aiTextMaxBytes {
		return text
	}
	return clipAt(text, aiTextMaxBytes) + "\n[output cut at 256 KiB]\n"
}
