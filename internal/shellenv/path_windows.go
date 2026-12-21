//go:build windows

package shellenv

import (
	"os"
	"time"

	"golang.org/x/sys/windows/registry"
)

const (
	systemEnvironmentKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
	userEnvironmentKey   = `Environment`
)

// PATH returns the PATH programs are looked up in. Windows has no login shell to ask: the process PATH is the one
// NexTerm started with, so the system and user PATH in the registry are added after it, and a program installed
// while NexTerm runs is found without restarting it. wait is unused here.
func (r *Resolver) PATH(time.Duration) string {
	return mergeWindowsPATH(os.Getenv("PATH"),
		registryPATH(registry.LOCAL_MACHINE, systemEnvironmentKey),
		registryPATH(registry.CURRENT_USER, userEnvironmentKey))
}

// registryPATH reads the Path value of an environment key, expanding a REG_EXPAND_SZ value; a missing key or
// value reads as empty.
func registryPATH(root registry.Key, path string) string {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	value, kind, err := key.GetStringValue("Path")
	if err != nil {
		return ""
	}
	if kind == registry.EXPAND_SZ {
		if expanded, err := registry.ExpandString(value); err == nil {
			value = expanded
		}
	}
	return value
}
