//go:build windows

package agent

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procGetSystemTimes       = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
)

// memoryStatusEx is MEMORYSTATUSEX.
type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

func newPlatformCollector(dataDir string, now func() time.Time) Collector {
	return newWindowsCollector(now, windowsReadings{
		times:  readSystemTimes,
		memory: readMemoryStatus,
		disk:   func() (total, available uint64, err error) { return readDiskSpace(dataDir) },
		uptime: windows.DurationSinceBoot,
	})
}

// readSystemTimes covers all processors up to 64. With more, GetSystemTimes sums only the processor group of the calling
// thread, so the use of such a device is that of one group.
func readSystemTimes() (systemTimes, error) {
	var idle, kernel, user windows.Filetime
	result, _, err := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if result == 0 {
		return systemTimes{}, fmt.Errorf("GetSystemTimes: %w", err)
	}
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return systemTimes{idle: ticks(idle), kernel: ticks(kernel), user: ticks(user)}, nil
}

func readMemoryStatus() (total, available uint64, err error) {
	var status memoryStatusEx
	status.length = uint32(unsafe.Sizeof(status))
	result, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status)))
	if result == 0 {
		return 0, 0, fmt.Errorf("GlobalMemoryStatusEx: %w", err)
	}
	return status.totalPhys, status.availPhys, nil
}

func readDiskSpace(dir string) (total, available uint64, err error) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	if err := windows.GetDiskFreeSpaceEx(path, &available, &total, nil); err != nil {
		return 0, 0, fmt.Errorf("GetDiskFreeSpaceEx %s: %w", dir, err)
	}
	return total, available, nil
}
