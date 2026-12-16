package agent

import (
	"errors"
	"io"
	"path/filepath"

	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

const (
	// agentLogName is the agent's log file under <data-dir>/logs. launchd and the Windows scheduled task keep no
	// output of the agent, so without it a line such as a replaced helper would be lost.
	agentLogName = "agent.log"
	// agentLogMaxBytes and agentLogBackups bound the log to about 3 MiB: agent.log, agent.log.1 and agent.log.2.
	agentLogMaxBytes int64 = 1 << 20
	agentLogBackups        = 2
)

// newAgentLogger writes the agent's records, redacted, to stderr and to a size-bounded agent.log in the data
// directory. Under systemd stderr is the journal already, so the file is skipped there; NEXTERM_LOG_LEVEL,
// NEXTERM_LOG_FORMAT and NEXTERM_LOG_FILE apply as they do to the desktop and the server. When the file cannot be
// opened the logger writes to stderr alone and fileErr says why; envErr reports an invalid NEXTERM_LOG_* value,
// which keeps its default.
func newAgentLogger(dataDir string, getenv func(string) string, stderr io.Writer) (logger *applog.Logger, fileErr, envErr error) {
	options, envErr := applog.ParseEnv(getenv)
	options.SkipFileUnderJournal = true
	options.MaxFileBytes = agentLogMaxBytes
	options.MaxBackups = agentLogBackups
	logDir := filepath.Join(dataDir, "logs")
	if err := protectAgentLogDir(logDir); err != nil {
		// An unprotected directory is never written to.
		options.File = applog.FileOff
		fileErr = err
	}
	var openErr error
	logger, openErr = applog.NewLoggerWithOptions(platform.Paths{DataDir: dataDir, LogDir: logDir, LogFile: filepath.Join(logDir, agentLogName)}, stderr, options)
	return logger, errors.Join(fileErr, openErr), envErr
}
