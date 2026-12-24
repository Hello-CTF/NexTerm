//go:build windows

package agent

import (
	"testing"
	"time"
)

func TestWindowsCollectorSamplesHostMetrics(t *testing.T) {
	collector := NewCollector(t.TempDir(), time.Now)
	for range 2 {
		sample, err := collector.Collect()
		if err != nil {
			t.Fatal(err)
		}
		if sample.TS <= 0 || sample.UptimeS <= 0 {
			t.Fatalf("sample timing = %+v", sample)
		}
		if sample.MemUsed <= 0 || sample.MemUsed >= sample.MemTotal {
			t.Fatalf("memory sample = %+v", sample)
		}
		if sample.DiskUsed <= 0 || sample.DiskUsed > sample.DiskTotal {
			t.Fatalf("disk sample = %+v", sample)
		}
		if sample.CPUPct < 0 || sample.CPUPct > 100 {
			t.Fatalf("cpu percent = %v, want within [0,100]", sample.CPUPct)
		}
	}
}
