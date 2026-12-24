package agent

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// windowsCPUInterval is the time between the two readings when there is no earlier one to measure from.
const windowsCPUInterval = time.Second

// systemTimes are the summed times of all processors since the start as GetSystemTimes gives them: kernel includes idle.
type systemTimes struct {
	idle, kernel, user uint64
}

type windowsReadings struct {
	times func() (systemTimes, error)
	// memory and disk return bytes. The disk values are those of the agent's user, so that a disk quota counts.
	memory func() (total, available uint64, err error)
	disk   func() (total, available uint64, err error)
	uptime func() time.Duration
}

// windowsCollector makes the samples of a Windows device. As on Linux and macOS a sample is complete or it is not sent: a
// server would store a missing value as 0.
type windowsCollector struct {
	host  windowsReadings
	now   func() time.Time
	sleep func(time.Duration)

	mu   sync.Mutex
	prev *systemTimes
}

func newWindowsCollector(now func() time.Time, host windowsReadings) *windowsCollector {
	if now == nil {
		now = time.Now
	}
	return &windowsCollector{host: host, now: now, sleep: time.Sleep}
}

func (c *windowsCollector) Collect() (Sample, error) {
	cpu, err := c.cpuPercent()
	if err != nil {
		return Sample{}, err
	}
	memTotal, memAvailable, err := c.host.memory()
	if err != nil {
		return Sample{}, err
	}
	memUsed, err := usedBytes("memory", memTotal, memAvailable)
	if err != nil {
		return Sample{}, err
	}
	diskTotal, diskAvailable, err := c.host.disk()
	if err != nil {
		return Sample{}, err
	}
	diskUsed, err := usedBytes("disk", diskTotal, diskAvailable)
	if err != nil {
		return Sample{}, err
	}
	return Sample{
		TS:        c.now().UnixMilli(),
		CPUPct:    cpu,
		MemUsed:   memUsed,
		MemTotal:  int64(memTotal),
		DiskUsed:  diskUsed,
		DiskTotal: int64(diskTotal),
		UptimeS:   int64(c.host.uptime() / time.Second),
	}, nil
}

// cpuPercent is the processor use since the last sample. The first sample, and one so soon that the clock of the processor
// times has not moved, waits for a second reading.
func (c *windowsCollector) cpuPercent() (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.host.times()
	if err != nil {
		return 0, err
	}
	if c.prev != nil {
		if percent, ok := busyPercent(*c.prev, current); ok {
			c.prev = &current
			return percent, nil
		}
	}
	first := current
	c.sleep(windowsCPUInterval)
	if current, err = c.host.times(); err != nil {
		return 0, err
	}
	c.prev = &current
	percent, ok := busyPercent(first, current)
	if !ok {
		return 0, errors.New("the processor times did not advance")
	}
	return percent, nil
}

// busyPercent is not ok when no time passed between the readings or a counter went back.
func busyPercent(from, to systemTimes) (float64, bool) {
	if to.idle < from.idle || to.kernel < from.kernel || to.user < from.user {
		return 0, false
	}
	total := (to.kernel - from.kernel) + (to.user - from.user)
	if total == 0 {
		return 0, false
	}
	idle := min(to.idle-from.idle, total)
	return float64(total-idle) * 100 / float64(total), true
}

func usedBytes(what string, total, available uint64) (int64, error) {
	if total == 0 || available > total {
		return 0, fmt.Errorf("unexpected %s values: %d of %d bytes available", what, available, total)
	}
	return int64(total - available), nil
}
