package kube

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// aiManifestMaxBytes bounds the rendered manifest kube_helm_release returns on request.
const aiManifestMaxBytes = 64 << 10

// AIHelmReleasesQuery selects the releases of kube_helm_releases.
type AIHelmReleasesQuery struct {
	Namespace     string
	AllNamespaces bool
}

// AIHelmReleaseQuery names one release of kube_helm_release; Revision 0 is the newest.
type AIHelmReleaseQuery struct {
	Namespace string
	Name      string
	Revision  int
	Manifest  bool
}

// AIHelmReleases prints the Helm releases of a namespace (or all of them) as helm list does.
func (s *Service) AIHelmReleases(ctx context.Context, assetID string, query AIHelmReleasesQuery) (string, error) {
	asset, c, err := s.aiConnect(ctx, assetID)
	if err != nil {
		return "", err
	}
	namespace := aiNamespace(asset, true, query.Namespace, query.AllNamespaces)
	if err := checkNamespace(namespace); err != nil {
		return "", err
	}
	list, err := c.helmReleases(ctx, namespace)
	if err != nil {
		return "", IPCError(err)
	}
	var out strings.Builder
	if len(list.Releases) == 0 {
		if namespace == "" {
			out.WriteString(msg.T("No Helm releases in any namespace") + "\n")
		} else {
			out.WriteString(msg.Sprintf("No Helm releases in namespace %s", namespace) + "\n")
		}
	} else {
		writer := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, "NAME\tNAMESPACE\tREVISION\tUPDATED\tSTATUS\tCHART\tAPP VERSION")
		for _, release := range list.Releases {
			if release.Error != "" {
				fmt.Fprintf(writer, "%s\t%s\t%d\t\t%s\t(unreadable: %s)\t\n", release.Name, release.Namespace, release.Revision, release.Status, release.Error)
				continue
			}
			fmt.Fprintf(writer, "%s\t%s\t%d\t%s\t%s\t%s-%s\t%s\n", release.Name, release.Namespace, release.Revision, release.Updated, release.Status, release.Chart, release.ChartVersion, release.AppVersion)
		}
		_ = writer.Flush()
	}
	for _, warning := range list.Warnings {
		fmt.Fprintf(&out, "[%s]\n", warning)
	}
	if list.Truncated {
		out.WriteString("[the list stopped at its limit; name a namespace to narrow it]\n")
	}
	return clipText(out.String()), nil
}

// AIHelmRelease prints one release: status, chart, history and the user-supplied values with credentials
// redacted; the rendered manifest (redacted and cut at 64 KiB) only when asked.
func (s *Service) AIHelmRelease(ctx context.Context, assetID string, query AIHelmReleaseQuery) (string, error) {
	if query.Revision < 0 {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The revision cannot be negative"))
	}
	asset, c, err := s.aiConnect(ctx, assetID)
	if err != nil {
		return "", err
	}
	namespace := aiNamespace(asset, true, query.Namespace, false)
	if err := checkHelmTarget(namespace, query.Name); err != nil {
		return "", err
	}
	ref, record, err := c.helmRevision(ctx, namespace, query.Name, query.Revision)
	if err != nil {
		return "", IPCError(err)
	}
	detail := record.detail(ref)
	var out strings.Builder
	fmt.Fprintf(&out, "Release: %s\nNamespace: %s\nRevision: %d\nStatus: %s\nChart: %s-%s\n", detail.Name, detail.Namespace, detail.Revision, detail.Status, detail.Chart, detail.ChartVersion)
	if detail.AppVersion != "" {
		fmt.Fprintf(&out, "App version: %s\n", detail.AppVersion)
	}
	if detail.Updated != "" {
		fmt.Fprintf(&out, "Updated: %s\n", detail.Updated)
	}
	if detail.Description != "" {
		fmt.Fprintf(&out, "Description: %s\n", detail.Description)
	}
	if detail.Mismatch {
		out.WriteString("Warning: the stored release names another release, namespace or revision than its storage object; the storage object's are shown\n")
	}
	if history, err := c.helmHistory(ctx, namespace, query.Name); err == nil {
		out.WriteString("History (newest first):\n")
		writer := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, "  REVISION\tUPDATED\tSTATUS\tCHART\tAPP VERSION\tDESCRIPTION")
		for _, entry := range history {
			fmt.Fprintf(writer, "  %d\t%s\t%s\t%s-%s\t%s\t%s\n", entry.Revision, entry.Updated, entry.Status, entry.Chart, entry.ChartVersion, entry.AppVersion, strings.ReplaceAll(entry.Description, "\n", " "))
		}
		_ = writer.Flush()
	} else {
		fmt.Fprintf(&out, "History: unavailable (%s)\n", errorText(err))
	}
	out.WriteString("User-supplied values (credentials redacted):\n" + detail.Values)
	if query.Manifest {
		manifest := detail.Manifest
		cut := len(manifest) > aiManifestMaxBytes
		if cut {
			manifest = clipAt(manifest, aiManifestMaxBytes)
		}
		out.WriteString("Manifest (Secret values and credentials redacted):\n" + manifest)
		if cut {
			out.WriteString("\n[manifest cut at 64 KiB; read single objects with kube_get]\n")
		}
	}
	return clipText(out.String()), nil
}
