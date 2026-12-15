package takeover

import (
	"context"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

func (m *Manager) waitFor(ctx context.Context, tabID, pattern string, timeoutMS int64) (tools.Output, error) {
	regex, err := tools.CompileWaitPattern(pattern)
	if err != nil {
		return tools.Fail(msg.Errorf("Invalid regular expression: %w", err)), nil
	}
	if timeoutMS == 0 {
		timeoutMS = 10_000
	}
	if timeoutMS < 1 || timeoutMS > 60_000 {
		return tools.Fail(msg.Errorf("timeout_ms must be between 1 and 60000")), nil
	}
	waitContext, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		screen, err := m.deps.Snapshot(waitContext, tabID)
		if err != nil {
			if ctx.Err() != nil {
				return tools.Output{}, ctx.Err()
			}
			return tools.Fail(err), nil
		}
		tail := screen.Tail
		if len(tail) == 0 {
			tail = strings.Split(screen.Text, "\n")
		}
		if len(tail) > 30 {
			tail = tail[len(tail)-30:]
		}
		if tools.MatchWaitLines(regex, tail) {
			return tools.OK(msg.T("Pattern appeared")), nil
		}
		select {
		case <-ctx.Done():
			return tools.Output{}, ctx.Err()
		case <-waitContext.Done():
			if len(tail) > 10 {
				tail = tail[len(tail)-10:]
			}
			return tools.Output{Text: msg.Sprintf("Wait timed out. Recent output:\n%s", strings.Join(tail, "\n")), ExitCode: 1}, nil
		case <-ticker.C:
		}
	}
}
