//go:build !windows

package agent

// protectAgentLogDir has nothing to do here: the log directory is created 0700 and its files 0600.
func protectAgentLogDir(string) error { return nil }
