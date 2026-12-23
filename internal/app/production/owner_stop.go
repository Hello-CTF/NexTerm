package production

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// ownerStopTimeout bounds each waiting step of StopOwner.
const ownerStopTimeout = 10 * time.Second

// StopOwner ends everything this server runs for one account and returns what it could not stop, nil when nothing is
// left. The caller changes the account's mode first: the ownerGate then keeps everything from starting again. It
// deletes no user data and may be called again. What starts work ends before what the work runs on.
//
// Durable terminals are detached, not ended: they are processes on the user's own hosts, which the apps can attach
// to again.
func (p *Production) StopOwner(ctx context.Context, ownerID string) error {
	if p == nil || ownerID == "" {
		return nil
	}
	ctx = ipc.WithUserID(context.WithoutCancel(ctx), ownerID)
	services := &p.Services
	// A fresh event per call: the cleanups answer a repeated event without looking again.
	event := "stop:" + ids.New()
	var errs []error
	wait := func(step func(ctx context.Context)) {
		stepCtx, cancel := context.WithTimeout(ctx, ownerStopTimeout)
		defer cancel()
		step(stepCtx)
	}

	if services.watches != nil {
		wait(func(ctx context.Context) {
			if err := services.watches.stopOwner(ctx, ownerID); err != nil {
				errs = append(errs, fmt.Errorf("stop AI watches: %w", err))
			}
		})
	}
	// Cancelling a job cancels the AI run it waits for; the runs left after it are the user's own.
	if services.cron != nil && services.cron.scheduler != nil {
		wait(func(ctx context.Context) {
			if left := services.cron.scheduler.StopOwner(ctx, ownerID); left > 0 {
				errs = append(errs, fmt.Errorf("%d scheduled jobs are still running", left))
			}
		})
	}
	if services.Agent != nil {
		wait(func(ctx context.Context) {
			if left := services.Agent.CancelOwner(ctx, ownerID); left > 0 {
				errs = append(errs, fmt.Errorf("%d AI runs are still running", left))
			}
		})
	}
	if services.Takeover != nil {
		services.Takeover.PreemptOwner(ownerID, msg.T("Stopped because this server no longer runs tasks for the account"))
	}
	if services.ExecBatches != nil {
		services.ExecBatches.CancelOwner(ctx, ownerID, event, nil)
	}
	if services.Runbook != nil {
		services.Runbook.CancelOwner(ctx, ownerID, event, nil)
	}
	if services.voice != nil {
		services.voice.service.CancelOwner(ownerID)
	}
	if services.inventory != nil {
		wait(func(ctx context.Context) {
			if err := services.inventory.pauseWatch(ctx, ownerID); err != nil {
				errs = append(errs, fmt.Errorf("stop inventory watch: %w", err))
			}
		})
	}
	if services.fsWatches != nil {
		services.fsWatches.stopOwner(ownerID)
	}
	if services.Forward != nil {
		for _, spec := range services.Forward.ListFor(ctx) {
			if err := services.Forward.RemoveFor(ctx, spec.ID); err != nil {
				errs = append(errs, fmt.Errorf("stop forward %s: %w", spec.ID, err))
			}
		}
	}
	errs = append(errs, p.stopOwnerSessions(ctx))
	if services.Transcripts != nil {
		wait(func(ctx context.Context) {
			if err := services.Transcripts.flush(ctx); err != nil {
				errs = append(errs, fmt.Errorf("write the last recordings: %w", err))
			}
		})
	}
	return errors.Join(errs...)
}

func (p *Production) stopOwnerSessions(ctx context.Context) error {
	sessions := p.Services.Sessions
	if sessions == nil {
		return nil
	}
	infos, err := sessions.ListSessionsFor(ctx)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}
	var errs []error
	for _, info := range infos {
		for _, tabID := range info.Tabs {
			err := sessions.ReleaseDurableTabFor(ctx, tabID)
			if errors.Is(err, session.ErrUnsupported) {
				err = sessions.KillTabFor(ctx, tabID)
			}
			if err != nil && !errors.Is(err, session.ErrTabNotFound) && !errors.Is(err, session.ErrSessionNotFound) {
				errs = append(errs, fmt.Errorf("close terminal %s: %w", tabID, err))
			}
		}
		// The first call ends the connection, the second removes the record that is left without terminals.
		for range 2 {
			if err := sessions.DisconnectFor(ctx, info.ID); err != nil {
				if !errors.Is(err, session.ErrSessionNotFound) {
					errs = append(errs, fmt.Errorf("disconnect session %s: %w", info.ID, err))
				}
				break
			}
		}
	}
	left, err := sessions.ListSessionsFor(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list sessions: %w", err))...)
	}
	if len(left) > 0 {
		errs = append(errs, fmt.Errorf("%d sessions are still open", len(left)))
	}
	return errors.Join(errs...)
}
