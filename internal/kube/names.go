package kube

import (
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	pathvalidation "k8s.io/apimachinery/pkg/api/validation/path"
	"k8s.io/apimachinery/pkg/util/validation"
)

// checkNamespace accepts an empty namespace (the caller decides what it means) or a DNS-1123 label, which is what
// the API server requires of a namespace name.
func checkNamespace(namespace string) error {
	if namespace == "" || len(validation.IsDNS1123Label(namespace)) == 0 {
		return nil
	}
	return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("%q is not a valid namespace name", namespace))
}

// checkName accepts an object name that can only name that object in a request path. Pods, services and
// namespaces must be DNS-1123 names as the API server requires; other kinds keep the API server's own path rule
// (no "/" or "%", not "." or ".."), since some, such as RBAC roles named "system:...", are not DNS names.
func checkName(resource, name string) error {
	if strings.TrimSpace(name) == "" {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The object name cannot be empty"))
	}
	var problems []string
	switch resource {
	case "pods":
		problems = validation.IsDNS1123Subdomain(name)
	case "services", "namespaces":
		problems = validation.IsDNS1123Label(name)
	default:
		problems = pathvalidation.IsValidPathSegmentName(name)
		if len(name) > validation.DNS1123SubdomainMaxLength || strings.ContainsFunc(name, func(r rune) bool { return r < 0x21 || r == 0x7f }) {
			problems = append(problems, "invalid")
		}
	}
	if len(problems) > 0 {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("%q is not a valid object name", name))
	}
	return nil
}

// checkObject checks the namespace and the name of one object of a resource.
func checkObject(resource, namespace, name string) error {
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	return checkName(resource, name)
}

// checkContainer accepts an empty container name (the pod's only one) or a DNS-1123 label.
func checkContainer(container string) error {
	if container == "" || len(validation.IsDNS1123Label(container)) == 0 {
		return nil
	}
	return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("%q is not a valid container name", container))
}
