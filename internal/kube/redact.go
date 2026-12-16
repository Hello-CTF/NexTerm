package kube

import (
	"regexp"
	"strings"
)

// secretEnvWords mark an environment variable whose value is a credential.
var secretEnvWords = []string{
	"PASSWORD", "PASSWD", "PASSPHRASE", "PASS", "COOKIE", "PWD", "SECRET", "TOKEN", "KEY", "CREDENTIAL", "AUTH", "PRIVATE", "DSN", "CONN", "CERT",
}

// urlPassword finds the password of a URL's userinfo, such as postgres://app:pw@db; the user and the host stay.
var urlPassword = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s/:@]*):[^\s/@]*@`)

// redactURLs replaces the userinfo password of every URL in the string fields of a value, in place.
func redactURLs(value any) any {
	switch typed := value.(type) {
	case string:
		return urlPassword.ReplaceAllString(typed, "${1}:"+redactedValue+"@")
	case map[string]any:
		for key, item := range typed {
			typed[key] = redactURLs(item)
		}
	case []any:
		for index, item := range typed {
			typed[index] = redactURLs(item)
		}
	}
	return value
}

// secretEnvName reports whether an environment variable name looks like it holds a credential.
func secretEnvName(name string) bool {
	upper := strings.ToUpper(name)
	for _, word := range secretEnvWords {
		if strings.Contains(upper, word) {
			return true
		}
	}
	return false
}

// RedactObject removes what a read view must never show, on the parsed object before it is rendered: managed
// fields, the last-applied annotation (it repeats the whole object), every value of a Secret's data and
// stringData and all of a Secret's annotations (tools such as Helm keep the values in them), every binaryData
// value, the value of each container environment variable whose name looks like a credential, and the password
// in any URL of a string field (an env value, a ConfigMap entry, a custom resource field).
func RedactObject(ref KubeResourceRef, object map[string]any) {
	kind, _ := object["kind"].(string)
	secret := (ref.Group == "" && ref.Resource == "secrets") || kind == "Secret"
	if metadata, ok := object["metadata"].(map[string]any); ok {
		delete(metadata, "managedFields")
		if secret {
			delete(metadata, "annotations")
		} else if annotations, ok := metadata["annotations"].(map[string]any); ok {
			if _, found := annotations[LastAppliedAnnotation]; found {
				annotations[LastAppliedAnnotation] = redactedValue
			}
		}
	}
	fields := []string{"binaryData"}
	if secret {
		fields = append(fields, "data", "stringData")
	}
	for _, field := range fields {
		if values, ok := object[field].(map[string]any); ok {
			for key := range values {
				values[key] = redactedValue
			}
		}
	}
	for _, spec := range podSpecs(object) {
		redactPodSpec(spec)
	}
	redactURLs(object)
}

// podSpecs finds the pod specs of an object: a Pod's, a PodTemplate's and a workload's template (Deployment,
// StatefulSet, DaemonSet, ReplicaSet, ReplicationController, Job) and a CronJob's job template.
func podSpecs(object map[string]any) []map[string]any {
	var specs []map[string]any
	add := func(value any, path ...string) {
		for _, key := range path {
			parent, ok := value.(map[string]any)
			if !ok {
				return
			}
			value = parent[key]
		}
		if spec, ok := value.(map[string]any); ok {
			specs = append(specs, spec)
		}
	}
	add(object, "spec")
	add(object, "template", "spec")
	add(object, "spec", "template", "spec")
	add(object, "spec", "jobTemplate", "spec", "template", "spec")
	return specs
}

func redactPodSpec(spec map[string]any) {
	for _, field := range []string{"containers", "initContainers", "ephemeralContainers"} {
		containers, _ := spec[field].([]any)
		for _, item := range containers {
			container, _ := item.(map[string]any)
			env, _ := container["env"].([]any)
			for _, entry := range env {
				variable, _ := entry.(map[string]any)
				name, _ := variable["name"].(string)
				if _, has := variable["value"]; has && secretEnvName(name) {
					variable["value"] = redactedValue
				}
			}
		}
	}
}
