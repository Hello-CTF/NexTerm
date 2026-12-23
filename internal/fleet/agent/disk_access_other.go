//go:build !darwin || ios

package agent

// probeFullDiskAccess has nothing to report: only macOS has this permission. iOS apps run no device agent terminals.
func probeFullDiskAccess() string { return "" }
