package kube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// listLimit bounds the rows of one list; a larger list is marked truncated.
const listLimit = 2000

// watchTimeoutSeconds ends a watch on the server side; the viewer then lists again.
const watchTimeoutSeconds = 1800

func listQuery(labelSelector string) url.Values {
	query := url.Values{}
	if labelSelector != "" {
		query.Set("labelSelector", labelSelector)
	}
	return query
}

// list reads a resource kind as a server-side Table, so the columns are the ones kubectl prints.
func (c *client) list(ctx context.Context, resource KubeResource, namespace, labelSelector string) (KubeTable, error) {
	query := listQuery(labelSelector)
	query.Set("limit", strconv.Itoa(listLimit))
	data, err := c.do(ctx, request{method: http.MethodGet, path: resourcePath(resource.ref(), resource.Namespaced, namespace, "", ""), query: query, accept: acceptTable})
	if err != nil {
		return KubeTable{}, err
	}
	var table metav1.Table
	if err := json.Unmarshal(data, &table); err != nil {
		return KubeTable{}, err
	}
	result := KubeTable{
		Columns:         make([]KubeColumn, 0, len(table.ColumnDefinitions)),
		Rows:            tableRows(table.Rows),
		ResourceVersion: table.ResourceVersion,
		Truncated:       table.Continue != "",
	}
	for _, column := range table.ColumnDefinitions {
		result.Columns = append(result.Columns, KubeColumn{
			Name: column.Name, Type: column.Type, Format: column.Format, Description: column.Description, Priority: column.Priority,
		})
	}
	return result, nil
}

type rowObject struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		UID       string `json:"uid"`
	} `json:"metadata"`
}

func tableRows(rows []metav1.TableRow) []KubeRow {
	result := make([]KubeRow, 0, len(rows))
	for _, row := range rows {
		var object rowObject
		if len(row.Object.Raw) > 0 {
			_ = json.Unmarshal(row.Object.Raw, &object)
		}
		cells := row.Cells
		if cells == nil {
			cells = []any{}
		}
		uid := object.Metadata.UID
		if uid == "" {
			uid = object.Metadata.Namespace + "/" + object.Metadata.Name
		}
		result = append(result, KubeRow{UID: uid, Name: object.Metadata.Name, Namespace: object.Metadata.Namespace, Cells: cells})
	}
	return result
}

type watchFrame struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

// watch follows the changes of a listed resource kind from resourceVersion and calls send for each change. It
// returns when the context ends, the server closes the watch or the watch fails; the caller then tells the
// viewer to list again.
func (c *client) watch(ctx context.Context, resource KubeResource, namespace, labelSelector, resourceVersion string, send func(KubeWatchEvent) error) error {
	query := listQuery(labelSelector)
	query.Set("watch", "true")
	query.Set("allowWatchBookmarks", "true")
	query.Set("timeoutSeconds", strconv.Itoa(watchTimeoutSeconds))
	if resourceVersion != "" {
		query.Set("resourceVersion", resourceVersion)
	}
	response, err := c.open(ctx, request{method: http.MethodGet, path: resourcePath(resource.ref(), resource.Namespaced, namespace, "", ""), query: query, accept: acceptTable})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	stop := context.AfterFunc(ctx, func() { _ = response.Body.Close() })
	defer stop()
	decoder := json.NewDecoder(response.Body)
	for {
		var frame watchFrame
		if err := decoder.Decode(&frame); err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		switch frame.Type {
		case "ADDED", "MODIFIED", "DELETED":
			var table metav1.Table
			if err := json.Unmarshal(frame.Object, &table); err != nil {
				return err
			}
			if err := send(KubeWatchEvent{Type: frame.Type, Rows: tableRows(table.Rows)}); err != nil {
				return err
			}
		case "ERROR":
			var status metav1.Status
			_ = json.Unmarshal(frame.Object, &status)
			return &APIError{Code: int(status.Code), Reason: string(status.Reason), Message: status.Message}
		}
	}
}
