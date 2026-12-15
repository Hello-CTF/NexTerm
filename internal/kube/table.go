package kube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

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
	return decodeList(data, time.Now())
}

// tableHead reads the kind of a list response: a Table when the server honours the Table Accept header, otherwise
// the plain List some aggregated APIs return.
type tableHead struct {
	Kind     string `json:"kind"`
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
		Continue        string `json:"continue"`
	} `json:"metadata"`
	Items []json.RawMessage `json:"items"`
}

func decodeList(data []byte, now time.Time) (KubeTable, error) {
	var head tableHead
	if err := json.Unmarshal(data, &head); err != nil {
		return KubeTable{}, err
	}
	if head.Kind != "Table" {
		rows := make([]KubeRow, 0, len(head.Items))
		for _, item := range head.Items {
			rows = append(rows, objectRow(item, now))
		}
		return KubeTable{Columns: fallbackColumns(), Rows: rows, ResourceVersion: head.Metadata.ResourceVersion, Truncated: head.Metadata.Continue != ""}, nil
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

// fallbackColumns are the columns of a resource whose server does not print tables: its name and age.
func fallbackColumns() []KubeColumn {
	return []KubeColumn{
		{Name: "Name", Type: "string", Format: "name"},
		{Name: "Age", Type: "string"},
	}
}

func objectRow(raw json.RawMessage, now time.Time) KubeRow {
	var object rowObject
	_ = json.Unmarshal(raw, &object)
	age := ""
	if !object.Metadata.CreationTimestamp.IsZero() {
		age = shortDuration(now.Sub(object.Metadata.CreationTimestamp.Time))
	}
	return KubeRow{UID: rowUID(object), Name: object.Metadata.Name, Namespace: object.Metadata.Namespace, Cells: []any{object.Metadata.Name, age}}
}

// shortDuration prints an age the way kubectl does in its largest unit: 45s, 12m, 5h, 3d.
func shortDuration(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return strconv.Itoa(int(d/time.Second)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	default:
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	}
}

type rowObject struct {
	Metadata struct {
		Name              string      `json:"name"`
		Namespace         string      `json:"namespace"`
		UID               string      `json:"uid"`
		CreationTimestamp metav1.Time `json:"creationTimestamp"`
	} `json:"metadata"`
}

func rowUID(object rowObject) string {
	if object.Metadata.UID != "" {
		return object.Metadata.UID
	}
	return object.Metadata.Namespace + "/" + object.Metadata.Name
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
		result = append(result, KubeRow{UID: rowUID(object), Name: object.Metadata.Name, Namespace: object.Metadata.Namespace, Cells: cells})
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
			rows, err := watchRows(frame.Object, time.Now())
			if err != nil {
				return err
			}
			if err := send(KubeWatchEvent{Type: frame.Type, Rows: rows}); err != nil {
				return err
			}
		case "ERROR":
			var status metav1.Status
			_ = json.Unmarshal(frame.Object, &status)
			return &APIError{Code: int(status.Code), Reason: string(status.Reason), Message: status.Message}
		}
	}
}

// watchRows reads the object of a watch event: a Table of the changed rows, or the plain object itself when the
// server does not print tables for the resource.
func watchRows(raw json.RawMessage, now time.Time) ([]KubeRow, error) {
	var head tableHead
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	if head.Kind != "Table" {
		return []KubeRow{objectRow(raw, now)}, nil
	}
	var table metav1.Table
	if err := json.Unmarshal(raw, &table); err != nil {
		return nil, err
	}
	return tableRows(table.Rows), nil
}
