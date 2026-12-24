package agent

import (
	"errors"
	"testing"
	"time"
)

type windowsHostFixture struct {
	times                     []systemTimes
	memTotal, memAvailable    uint64
	diskTotal, diskAvailable  uint64
	timesErr, memErr, diskErr error
	slept                     time.Duration
	lastTimes                 systemTimes
}

func (f *windowsHostFixture) collector() *windowsCollector {
	c := newWindowsCollector(func() time.Time { return time.UnixMilli(1_700_000_000_000) }, windowsReadings{
		times: func() (systemTimes, error) {
			if len(f.times) > 0 {
				f.lastTimes, f.times = f.times[0], f.times[1:]
			}
			return f.lastTimes, f.timesErr
		},
		memory: func() (uint64, uint64, error) { return f.memTotal, f.memAvailable, f.memErr },
		disk:   func() (uint64, uint64, error) { return f.diskTotal, f.diskAvailable, f.diskErr },
		uptime: func() time.Duration { return 90*time.Minute + 700*time.Millisecond },
	})
	c.sleep = func(d time.Duration) { f.slept += d }
	return c
}

func newWindowsHostFixture(times ...systemTimes) *windowsHostFixture {
	return &windowsHostFixture{times: times, memTotal: 16 << 30, memAvailable: 4 << 30, diskTotal: 1000, diskAvailable: 300}
}

func TestWindowsCollectorSample(t *testing.T) {
	// Kernel time includes idle time: 100 idle of 200 kernel and 200 user is 75 % busy.
	host := newWindowsHostFixture(systemTimes{idle: 1000, kernel: 2000, user: 500}, systemTimes{idle: 1100, kernel: 2200, user: 700},
		systemTimes{idle: 1500, kernel: 2600, user: 700})
	collector := host.collector()
	sample, err := collector.Collect()
	if err != nil {
		t.Fatal(err)
	}
	want := Sample{TS: 1_700_000_000_000, CPUPct: 75, MemUsed: 12 << 30, MemTotal: 16 << 30, DiskUsed: 700, DiskTotal: 1000, UptimeS: 5400}
	if sample != want {
		t.Fatalf("sample = %+v, want %+v", sample, want)
	}
	if host.slept != windowsCPUInterval {
		t.Fatalf("the first sample waited %s, want %s", host.slept, windowsCPUInterval)
	}
	if sample, err = collector.Collect(); err != nil || sample.CPUPct != 0 {
		t.Fatalf("idle sample = %+v, %v", sample, err)
	}
	if host.slept != windowsCPUInterval {
		t.Fatal("the second sample waited although an earlier reading existed")
	}
}

func TestWindowsCollectorMeasuresAgainWhenTheTimesDidNotMove(t *testing.T) {
	still := systemTimes{idle: 100, kernel: 200, user: 100}
	host := newWindowsHostFixture(systemTimes{}, still, still, systemTimes{idle: 100, kernel: 300, user: 200})
	collector := host.collector()
	if _, err := collector.Collect(); err != nil {
		t.Fatal(err)
	}
	sample, err := collector.Collect()
	if err != nil || sample.CPUPct != 100 {
		t.Fatalf("sample = %+v, %v; want the use of the new interval", sample, err)
	}
}

// A value that cannot be read must not reach the server as 0, so there is no sample at all.
func TestWindowsCollectorSendsNoPartialSample(t *testing.T) {
	failure := errors.New("refused")
	start, end := systemTimes{}, systemTimes{idle: 1, kernel: 2, user: 3}
	for name, change := range map[string]func(*windowsHostFixture){
		"processor times":       func(h *windowsHostFixture) { h.timesErr = failure },
		"processor times stuck": func(h *windowsHostFixture) { h.times = []systemTimes{end} },
		"memory":                func(h *windowsHostFixture) { h.memErr = failure },
		"no memory":             func(h *windowsHostFixture) { h.memTotal, h.memAvailable = 0, 0 },
		"disk":                  func(h *windowsHostFixture) { h.diskErr = failure },
		"more free than total":  func(h *windowsHostFixture) { h.diskAvailable = h.diskTotal + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			host := newWindowsHostFixture(start, end)
			change(host)
			if sample, err := host.collector().Collect(); err == nil {
				t.Fatalf("sample = %+v, want an error", sample)
			}
		})
	}
}
