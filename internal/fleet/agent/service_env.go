package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/shellenv"
)

// shellFile is the explicit shell setting inside the data directory.
func shellFile(dataDir string) string { return filepath.Join(dataDir, shellenv.ShellFileName) }

// useDataDirShell points the process shell resolution at the explicit shell setting of dataDir, so the
// supervisor helper this process starts inherits it.
func useDataDirShell(dataDir string) {
	_ = os.Setenv(shellenv.ShellFileEnv, shellFile(dataDir))
}

// applyShellFlag stores the explicit shell requested with --shell; "auto" clears it. An empty value leaves
// the current setting untouched.
func applyShellFlag(dataDir, value string) (string, error) {
	value = strings.TrimSpace(value)
	switch {
	case value == "":
		return "", nil
	case value == "auto":
		if err := shellenv.WriteShellFile(dataDir, ""); err != nil {
			return "", err
		}
		return msg.T("Cleared the explicit shell setting; using the account's login shell"), nil
	case !shellenv.ValidateShell(value):
		return "", msg.Errorf("--shell %q is not a usable shell (it must be an executable absolute path and cannot be nologin/false)", value)
	}
	if err := shellenv.WriteShellFile(dataDir, value); err != nil {
		return "", err
	}
	return msg.Sprintf("Explicit shell is set: %s", value), nil
}

// printRuntimeShell reports the shell new terminals would use and the environment resolved from it, plus the
// last result recorded by the running helper.
func printRuntimeShell(stdout io.Writer, dataDir string, getenv func(string) string, resolveWait time.Duration) {
	resolver := shellenv.New(shellenv.Options{
		Explicit: func() string {
			if value := strings.TrimSpace(getenv(shellenv.ShellEnv)); value != "" {
				return value
			}
			return shellenv.ReadShellFile(shellFile(dataDir))
		},
		Getenv: getenv,
	})
	choice := resolver.Shell("")
	fmt.Fprintf(stdout, "New terminal shell: %s (source: %s)\n", choice.Path, choice.Source)
	if choice.Note != "" {
		fmt.Fprintf(stdout, "Shell selection hint: %s\n", applog.RedactText(choice.Note))
	}
	resolver.Env(resolveWait)
	status := resolver.Status()
	if status.ResolvedAt.IsZero() {
		fmt.Fprintln(stdout, "Environment resolution: timed out without finishing; terminals will use the best environment available at the time")
	} else {
		printShellStatus(stdout, msg.T("Environment resolution"), status)
	}
	if last, ok := shellenv.LoadStatus(dataDir); ok {
		printShellStatus(stdout, msg.T("Latest resolution by the running helper"), last)
	}
}

func printShellStatus(stdout io.Writer, label string, status shellenv.Status) {
	fmt.Fprintf(stdout, "%s: shell=%s (%s) PATH source=%s method=%s time=%s duration=%dms\n",
		label, status.Shell, status.ShellSource, status.PathSource, status.Method,
		status.ResolvedAt.Format(time.RFC3339), status.DurationMS)
	if status.Error != "" {
		fmt.Fprintf(stdout, "%s error: %s\n", label, applog.RedactText(status.Error))
	}
}
