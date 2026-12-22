//go:build !windows

package kube

import (
	"os/exec"
	"syscall"
)

func pluginCmd(path string, args []string) (*exec.Cmd, error) {
	return exec.Command(path, args...), nil
}

// pluginTree is a running plugin and the processes it started.
type pluginTree struct{ cmd *exec.Cmd }

// startPluginTree starts the plugin in its own session: its process group can be killed as one, and it cannot
// prompt on a terminal NexTerm was started from.
func startPluginTree(cmd *exec.Cmd) (*pluginTree, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &pluginTree{cmd: cmd}, nil
}

func (t *pluginTree) kill() {
	_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	_ = t.cmd.Process.Kill()
}

func (t *pluginTree) close() {}
