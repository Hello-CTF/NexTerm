//go:build windows

package mount

import (
	"context"
	"os/exec"
	"syscall"

	"github.com/Hello-CTF/NexTerm/internal/pty"
)

func configureCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
}

// runInteractive runs a command that asks for a password on its console: net use does not read it from a pipe.
func runInteractive(ctx context.Context, input command) (commandResult, error) {
	session, err := pty.Start(ctx, pty.Config{Path: input.name, Args: input.args, Cols: 80, Rows: 40})
	if err != nil {
		return commandResult{}, commandContextError(ctx, err)
	}
	return runTerminal(ctx, session, input.stdin)
}
