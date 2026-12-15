package kube

import (
	"context"
	"net/http"
	"runtime"
	"testing"
	"time"
)

// A refused upgrade must not leave its HTTP connection open: through a jump host each one holds an SSH channel.
func TestRefusedStreamDialsLeaveNoConnections(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	base := fake.extra
	fake.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.URL.Path == "/api/v1/namespaces/default/pods/denied/portforward" || r.URL.Path == "/api/v1/namespaces/default/pods/denied/exec" {
			status(w, http.StatusForbidden, "forbidden")
			return true
		}
		return base(w, r, body)
	}
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	dial := func() {
		if _, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "denied", Port: 80}); err == nil {
			t.Fatal("the refused port forward dialed")
		}
		if _, err := service.Exec(ctx, "cluster-1", "default", "denied", ExecOptions{Command: []string{"sh"}}, nil, newSink()); err == nil {
			t.Fatal("the refused exec started")
		}
	}
	dial()
	settled := func(limit int) int {
		deadline := time.Now().Add(5 * time.Second)
		for {
			count := runtime.NumGoroutine()
			if count <= limit || time.Now().After(deadline) {
				return count
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// The baseline is the count once it stops changing.
	before := runtime.NumGoroutine()
	for range 50 {
		time.Sleep(20 * time.Millisecond)
		now := runtime.NumGoroutine()
		if now == before {
			break
		}
		before = now
	}
	for range 25 {
		dial()
	}
	// Each leaked connection would keep a read and a write goroutine on both ends: 50 dials would add about 200.
	if after := settled(before + 10); after > before+10 {
		t.Fatalf("goroutines grew from %d to %d after 50 refused dials", before, after)
	}
}
