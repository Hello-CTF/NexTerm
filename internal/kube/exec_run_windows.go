//go:build windows

package kube

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// pluginCmd prepares a plugin. Windows runs a batch file through cmd.exe, which parses the command line by its own
// rules, so that command line is written here instead of by os/exec.
func pluginCmd(path string, args []string) (*exec.Cmd, error) {
	// os/exec would add a missing extension by itself when the process starts, past the check for a batch file.
	if path = pluginFile(path, findExecutable); !isBatchFile(path) {
		return exec.Command(path, args...), nil
	}
	line, err := batchCommandLine(path, args)
	if err != nil {
		return nil, err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(filepath.Join(system, "cmd.exe"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
	return cmd, nil
}

// pluginTree is a running plugin and the processes it started, held in a job. The job does not kill on close: a
// browser the plugin opened for a sign-in stays open after the plugin ends.
type pluginTree struct{ job windows.Handle }

// startPluginTree starts the plugin without a console window. It starts suspended, so it cannot start a process
// before it is in the job. The window of a graphical sign-in is not hidden.
func startPluginTree(cmd *exec.Cmd) (*pluginTree, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags = windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	assignErr := errors.New("process handle is not available")
	err = cmd.Process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
	})
	if err = errors.Join(err, assignErr); err == nil {
		err = resumeProcess(uint32(cmd.Process.Pid))
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = windows.CloseHandle(job)
		return nil, err
	}
	return &pluginTree{job: job}, nil
}

// resumeProcess starts the only thread of a process created suspended; os/exec does not keep its handle.
func resumeProcess(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		return err
	}
	return err
}

func (t *pluginTree) kill() { _ = windows.TerminateJobObject(t.job, 1) }

func (t *pluginTree) close() { _ = windows.CloseHandle(t.job) }
