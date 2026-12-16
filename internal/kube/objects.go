package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"sigs.k8s.io/yaml"
)

const (
	mergePatch = "application/merge-patch+json"
	// RestartAnnotation is the pod template annotation kubectl rollout restart sets.
	RestartAnnotation = "kubectl.kubernetes.io/restartedAt"
)

var (
	podsRef     = KubeResourceRef{Version: "v1", Resource: "pods"}
	servicesRef = KubeResourceRef{Version: "v1", Resource: "services"}
)

// getYAML reads one object as YAML without its managed fields.
func (c *client) getYAML(ctx context.Context, resource KubeResource, namespace, name string) (string, error) {
	var object map[string]any
	if err := c.getJSON(ctx, resourcePath(resource.ref(), resource.Namespaced, namespace, name, ""), nil, &object); err != nil {
		return "", err
	}
	if metadata, ok := object["metadata"].(map[string]any); ok {
		delete(metadata, "managedFields")
	}
	data, err := yaml.Marshal(object)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// events lists the events of one object, newest first.
func (c *client) events(ctx context.Context, namespace, uid string) ([]KubeEvent, error) {
	query := url.Values{"fieldSelector": {"involvedObject.uid=" + uid}}
	path := "/api/v1/events"
	if namespace != "" {
		path = "/api/v1/namespaces/" + url.PathEscape(namespace) + "/events"
	}
	var list struct {
		Items []struct {
			Type           string `json:"type"`
			Reason         string `json:"reason"`
			Message        string `json:"message"`
			Count          int64  `json:"count"`
			LastTimestamp  string `json:"lastTimestamp"`
			EventTime      string `json:"eventTime"`
			FirstTimestamp string `json:"firstTimestamp"`
			Source         struct {
				Component string `json:"component"`
				Host      string `json:"host"`
			} `json:"source"`
			ReportingComponent string `json:"reportingComponent"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, path, query, &list); err != nil {
		return nil, err
	}
	events := make([]KubeEvent, 0, len(list.Items))
	for _, item := range list.Items {
		last := item.LastTimestamp
		for _, candidate := range []string{item.EventTime, item.FirstTimestamp} {
			if last == "" {
				last = candidate
			}
		}
		source := item.Source.Component
		if source == "" {
			source = item.ReportingComponent
		}
		count := item.Count
		if count == 0 {
			count = 1
		}
		events = append(events, KubeEvent{Type: item.Type, Reason: item.Reason, Message: item.Message, Count: count, Source: source, Last: last})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Last > events[j].Last })
	return events, nil
}

// namespaces lists the namespace names the credentials may list.
func (c *client) namespaces(ctx context.Context) ([]string, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, "/api/v1/namespaces", nil, &list); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.Metadata.Name)
	}
	sort.Strings(names)
	return names, nil
}

func (c *client) podContainers(ctx context.Context, namespace, name string) (KubePodContainers, error) {
	var pod struct {
		Spec struct {
			Containers          []struct{ Name string } `json:"containers"`
			InitContainers      []struct{ Name string } `json:"initContainers"`
			EphemeralContainers []struct{ Name string } `json:"ephemeralContainers"`
		} `json:"spec"`
	}
	if err := c.getJSON(ctx, resourcePath(podsRef, true, namespace, name, ""), nil, &pod); err != nil {
		return KubePodContainers{}, err
	}
	result := KubePodContainers{Containers: []string{}}
	for _, container := range pod.Spec.Containers {
		result.Containers = append(result.Containers, container.Name)
	}
	for _, container := range pod.Spec.EphemeralContainers {
		result.Containers = append(result.Containers, container.Name)
	}
	for _, container := range pod.Spec.InitContainers {
		result.InitContainers = append(result.InitContainers, container.Name)
	}
	return result, nil
}

func (c *client) delete(ctx context.Context, resource KubeResource, namespace, name string) error {
	body, _ := json.Marshal(map[string]any{"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background"})
	_, err := c.do(ctx, request{method: http.MethodDelete, path: resourcePath(resource.ref(), resource.Namespaced, namespace, name, ""), body: body, contentType: acceptJSON})
	return err
}

func (c *client) patch(ctx context.Context, resource KubeResource, namespace, name, subresource string, patch any) error {
	body, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, request{method: http.MethodPatch, path: resourcePath(resource.ref(), resource.Namespaced, namespace, name, subresource), body: body, contentType: mergePatch})
	return err
}

// Scalable reports whether the interface offers scaling for a kind.
func Scalable(ref KubeResourceRef) bool {
	return ref.Group == "apps" && (ref.Resource == "deployments" || ref.Resource == "statefulsets" || ref.Resource == "replicasets")
}

// Restartable reports whether the interface offers a rollout restart for a kind.
func Restartable(ref KubeResourceRef) bool {
	return ref.Group == "apps" && (ref.Resource == "deployments" || ref.Resource == "statefulsets" || ref.Resource == "daemonsets")
}

func (c *client) scale(ctx context.Context, resource KubeResource, namespace, name string, replicas int32) error {
	if !Scalable(resource.ref()) {
		return ipc.NewError(ipc.CodeBadParam, msg.T("Only deployments, stateful sets and replica sets can be scaled"))
	}
	if replicas < 0 {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The replica count cannot be negative"))
	}
	return c.patch(ctx, resource, namespace, name, "scale", map[string]any{"spec": map[string]any{"replicas": replicas}})
}

// replicas reads the desired replica count from the scale subresource.
func (c *client) replicas(ctx context.Context, resource KubeResource, namespace, name string) (int32, error) {
	if !Scalable(resource.ref()) {
		return 0, ipc.NewError(ipc.CodeBadParam, msg.T("Only deployments, stateful sets and replica sets can be scaled"))
	}
	var scale struct {
		Spec struct {
			Replicas int32 `json:"replicas"`
		} `json:"spec"`
	}
	err := c.getJSON(ctx, resourcePath(resource.ref(), resource.Namespaced, namespace, name, "scale"), nil, &scale)
	return scale.Spec.Replicas, err
}

func (c *client) restart(ctx context.Context, resource KubeResource, namespace, name string, now time.Time) error {
	if !Restartable(resource.ref()) {
		return ipc.NewError(ipc.CodeBadParam, msg.T("Only deployments, stateful sets and daemon sets can be restarted"))
	}
	return c.patch(ctx, resource, namespace, name, "", map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]any{RestartAnnotation: now.UTC().Format(time.RFC3339)},
	}}}})
}

// allowed asks the API server whether the credentials may perform a verb (SelfSubjectAccessReview).
func (c *client) allowed(ctx context.Context, namespace, verb, group, resource, subresource string) (bool, error) {
	return c.review(ctx, map[string]any{"namespace": namespace, "verb": verb, "group": group, "resource": resource, "subresource": subresource})
}

// allowedName asks whether the credentials may act on one object by name, which RBAC rules scoped to resourceNames
// grant where a review of the whole kind is denied.
func (c *client) allowedName(ctx context.Context, namespace, verb, group, resource, name string) (bool, error) {
	return c.review(ctx, map[string]any{"namespace": namespace, "verb": verb, "group": group, "resource": resource, "name": name})
}

func (c *client) review(ctx context.Context, attributes map[string]any) (bool, error) {
	body, _ := json.Marshal(map[string]any{
		"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview",
		"spec": map[string]any{"resourceAttributes": attributes},
	})
	data, err := c.do(ctx, request{method: http.MethodPost, path: "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", body: body, contentType: acceptJSON})
	if err != nil {
		return false, err
	}
	var review struct {
		Status struct {
			Allowed bool `json:"allowed"`
		} `json:"status"`
	}
	if err := json.Unmarshal(data, &review); err != nil {
		return false, err
	}
	return review.Status.Allowed, nil
}

// access checks the actions the interface offers for a kind. A cluster without the review API reports
// Checked false and every action allowed; the API server still enforces its rules on the action.
func (c *client) access(ctx context.Context, resource KubeResource, namespace string) KubeAccess {
	type check struct {
		target                             *bool
		verb, group, resource, subresource string
	}
	result := KubeAccess{Checked: true}
	checks := []check{{&result.Delete, "delete", resource.Group, resource.Resource, ""}, {&result.Patch, "patch", resource.Group, resource.Resource, ""}}
	if Scalable(resource.ref()) {
		checks = append(checks, check{&result.Scale, "patch", resource.Group, resource.Resource, "scale"})
	}
	if resource.ref() == podsRef {
		checks = append(checks, check{&result.Exec, "create", "", "pods", "exec"}, check{&result.Logs, "get", "", "pods", "log"})
	}
	if resource.ref() == podsRef || resource.ref() == servicesRef {
		checks = append(checks, check{&result.PortForward, "create", "", "pods", "portforward"})
	}
	var (
		wait   sync.WaitGroup
		mu     sync.Mutex
		failed bool
	)
	for _, item := range checks {
		wait.Add(1)
		go func() {
			defer wait.Done()
			allowed, err := c.allowed(ctx, namespace, item.verb, item.group, item.resource, item.subresource)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = true
				return
			}
			*item.target = allowed
		}()
	}
	wait.Wait()
	if failed {
		return KubeAccess{Delete: true, Patch: true, Scale: true, Exec: true, Logs: true, PortForward: true}
	}
	return result
}
