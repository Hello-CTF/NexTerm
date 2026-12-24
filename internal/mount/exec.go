package mount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type command struct {
	name        string
	args        []string
	stdin       []byte
	interactive bool
}

type commandResult struct {
	stdout string
	stderr string
}

type commandRunner interface {
	LookPath(string) (string, error)
	Run(context.Context, command) (commandResult, error)
}

type commandExitError struct {
	code int
}

func (e *commandExitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

type execRunner struct {
	timeout time.Duration
}

func (r execRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (r execRunner) Run(ctx context.Context, input command) (commandResult, error) {
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	if input.interactive {
		return runInteractive(ctx, input)
	}
	return runNative(ctx, input)
}

func runNative(ctx context.Context, input command) (commandResult, error) {
	process := exec.CommandContext(ctx, input.name, input.args...)
	process.Stdin = bytes.NewReader(input.stdin)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	process.Stdout = &stdout
	process.Stderr = &stderr
	configureCommand(process)
	err := commandContextError(ctx, process.Run())
	return commandResult{stdout: stdout.String(), stderr: stderr.String()}, err
}

type terminalSession interface {
	io.ReadWriteCloser
	Wait(context.Context) error
}

// runTerminal types stdin into a command started in a terminal under ctx and waits for its end. The console merges both
// outputs, so all of it is returned as stderr, which holds the reason of a failure.
func runTerminal(ctx context.Context, session terminalSession, stdin []byte) (commandResult, error) {
	var output bytes.Buffer
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		_, _ = io.Copy(&output, session)
	}()
	_, err := io.Copy(session, bytes.NewReader(stdin))
	if err == nil {
		err = session.Wait(ctx)
	}
	var exitErr *base.ExitError
	if errors.As(err, &exitErr) {
		err = &commandExitError{code: exitErr.Code}
	} else if err != nil {
		_ = session.Close()
	}
	<-outputDone
	_ = session.Close()
	return commandResult{stderr: output.String()}, commandContextError(ctx, err)
}

func commandContextError(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
