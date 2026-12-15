package kube

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestListFallsBackToPlainListsAndObjects(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	list := `{"kind":"WidgetList","metadata":{"resourceVersion":"42","continue":"more"},"items":[
		{"metadata":{"name":"a","namespace":"ns","uid":"u-a","creationTimestamp":"2026-01-07T12:00:00Z"}},
		{"metadata":{"name":"b","namespace":"ns","creationTimestamp":"2026-01-10T11:30:00Z"}}]}`
	table, err := decodeList([]byte(list), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Columns) != 2 || table.Columns[0].Name != "Name" || table.Columns[1].Name != "Age" {
		t.Fatalf("columns = %+v", table.Columns)
	}
	if table.ResourceVersion != "42" || !table.Truncated || len(table.Rows) != 2 {
		t.Fatalf("table = %+v", table)
	}
	if row := table.Rows[0]; row.UID != "u-a" || row.Name != "a" || row.Cells[1] != "3d" {
		t.Fatalf("row a = %+v", row)
	}
	if row := table.Rows[1]; row.UID != "ns/b" || row.Cells[1] != "30m" {
		t.Fatalf("row b = %+v", row)
	}

	rows, err := watchRows([]byte(`{"kind":"Widget","metadata":{"name":"c","namespace":"ns","uid":"u-c"}}`), now)
	if err != nil || len(rows) != 1 || rows[0].UID != "u-c" || rows[0].Cells[0] != "c" {
		t.Fatalf("watch rows = %+v, %v", rows, err)
	}
	rows, err = watchRows([]byte(`{"kind":"Table","rows":[{"cells":["d"],"object":{"metadata":{"name":"d","uid":"u-d"}}}]}`), now)
	if err != nil || len(rows) != 1 || rows[0].UID != "u-d" {
		t.Fatalf("table watch rows = %+v, %v", rows, err)
	}
}

func TestErrorBodiesThatAreNotStatusesAreTruncated(t *testing.T) {
	page := "<html>" + strings.Repeat("secret internal page ", 100) + "</html>"
	err := responseError(502, []byte(page))
	if len(err.Message) > maxErrorBody+20 || !strings.HasPrefix(err.Message, "HTTP 502 <html>") {
		t.Fatalf("message = %q (%d bytes)", err.Message, len(err.Message))
	}
	status := responseError(403, []byte(`{"kind":"Status","reason":"Forbidden","message":"pods is forbidden"}`))
	if status.Message != "pods is forbidden" || status.Reason != "Forbidden" {
		t.Fatalf("status = %+v", status)
	}
}

func TestExecWithoutStatusReportsAnUnknownExitCode(t *testing.T) {
	fake := newFakeCluster(t)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	sink := newSink()
	ctx := context.Background()
	id, err := service.Exec(ctx, "cluster-1", "default", "web-1", ExecOptions{Command: []string{"sh"}, Cols: 80, Rows: 24}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ExecInput(ctx, id, []byte("quit\n")); err != nil {
		t.Fatal(err)
	}
	for {
		event := sink.next(t)
		if event.Type != EventEnd {
			continue
		}
		if event.Code == nil || *event.Code != -1 {
			t.Fatalf("end = %+v", event)
		}
		break
	}
	sink.waitClosed(t)
	if kinds := strings.Join(auditor.kinds(), ","); kinds != "kube_exec" {
		t.Fatalf("audit = %s", kinds)
	}
}

func TestFailedExecIsAudited(t *testing.T) {
	fake := newFakeCluster(t)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	_, err := service.Exec(context.Background(), "cluster-1", "default", "missing-pod", ExecOptions{Command: []string{"sh"}}, nil, newSink())
	if err == nil {
		t.Fatal("exec into a missing pod succeeded")
	}
	auditor.mu.Lock()
	defer auditor.mu.Unlock()
	if len(auditor.entries) != 1 || auditor.entries[0].Kind != "kube_exec" || *auditor.entries[0].ExitCode != 1 {
		t.Fatalf("audit = %+v", auditor.entries)
	}
}

func TestReplicasReadsTheScaleSubresource(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	replicas, err := service.Replicas(context.Background(), "cluster-1", deploymentsResource, "default", "web")
	if err != nil || replicas != 4 {
		t.Fatalf("replicas = %d, %v", replicas, err)
	}
}
