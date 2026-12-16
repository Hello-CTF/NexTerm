package production

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/localhelper"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

// localHelperStatusDTO is the local helper state shown in settings and used to
// ask for consent before an outdated helper is restarted.
type localHelperStatusDTO struct {
	State           string `json:"state"`
	Reason          string `json:"reason,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable,omitempty"`
	ActiveSessions  int    `json:"activeSessions,omitempty"`
	ActivityKnown   bool   `json:"activityKnown,omitempty"`
	HelperProtocol  int    `json:"helperProtocol,omitempty"`
	HelperVersion   string `json:"helperVersion,omitempty"`
	ConsentToken    string `json:"consentToken,omitempty"`
	Warning         string `json:"warning,omitempty"`
	// Unreachable marks a component that runs but answers on no endpoint;
	// UnreachableToken names it and its running terminals for ending it.
	Unreachable      bool   `json:"unreachable,omitempty"`
	UnreachableToken string `json:"unreachableToken,omitempty"`
}

type localHelperRestartRequest struct {
	ConsentToken string `json:"consentToken"`
}

// localTerminalModeDTO is this device's choice for new local terminals:
// "durable" runs them in the local helper, "regular" keeps them in the app.
type localTerminalModeDTO struct {
	Mode string `json:"mode"`
}

// LocalTerminalModeSettingKey is a device-level setting read by the backend,
// so agent, cron and restored local terminals follow it too.
const LocalTerminalModeSettingKey = "local_helper.terminal_mode"

type localTerminalModeStore interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
	SettingSet(ctx context.Context, key, value string) error
}

func localTerminalMode(ctx context.Context, database localTerminalModeStore) (string, error) {
	if database == nil {
		return "durable", nil
	}
	value, found, err := database.SettingGet(ctx, LocalTerminalModeSettingKey)
	if err != nil {
		return "", err
	}
	if found && value == "regular" {
		return "regular", nil
	}
	return "durable", nil
}

// newProductionLocalTerminalMode resolves the device setting for the
// session manager, which keeps local terminals regular when it says so.
func newProductionLocalTerminalMode(database localTerminalModeStore) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		mode, err := localTerminalMode(ctx, database)
		if mode == "regular" {
			return session.TerminalModeRegular, err
		}
		return session.TerminalModeAuto, err
	}
}

func localHelperStatus(status localhelper.Status) localHelperStatusDTO {
	return localHelperStatusDTO{
		State: string(status.State), Reason: status.Reason, UpdateAvailable: status.UpdateAvailable,
		ActiveSessions: status.ActiveSessions, ActivityKnown: status.ActivityKnown,
		HelperProtocol: status.HelperProtocol, HelperVersion: status.HelperVersion,
		ConsentToken: status.ConsentToken, Warning: status.Warning,
		Unreachable: status.Unreachable, UnreachableToken: status.UnreachableToken,
	}
}

// newProductionLocalHelper returns the local helper service of a desktop or a
// single-account server, or nil when local terminals stay in-process: on
// mobile, when not requested, and on a multi-account server, where one helper
// would be shared by every account.
func newProductionLocalHelper(config ProductionConfig, singleAccount bool, logger *slog.Logger, events ipc.Emitter, rules supervisor.StateRuleSource) *localhelper.Service {
	if !config.LocalHelper || !singleAccount || !localhelper.Supported {
		return nil
	}
	if localHelperDisabledByEnv(os.Getenv(LocalHelperEnv)) {
		logger.Info("local helper disabled by environment; local terminals stay regular", "env", LocalHelperEnv)
		return nil
	}
	executable := config.LocalHelperExecutable
	if executable == "" {
		resolved, err := os.Executable()
		if err != nil {
			logger.Warn("resolve executable for the local helper; local terminals stay regular", "error", err)
			return nil
		}
		executable = resolved
	}
	return localhelper.New(localhelper.Config{
		StateDir:   localHelperStateDir(config),
		Executable: executable,
		Logger:     logger,
		StateRules: rules,
		OnChange: func(status localhelper.Status) {
			if status.State == localhelper.StateFailed {
				logger.Warn("local helper needs attention", "state", status.State, "reason", status.Reason)
			}
			_ = ipc.Emit(context.Background(), events, ipc.TopicLocalHelperStatus, localHelperStatus(status))
		},
	})
}

// localHelperStateDir returns the helper state directory. A desktop with a
// default data directory shares one helper with the NexTerm agent of the same
// OS user (ProductionConfig.SharedHelperStateDir); without a shared directory
// (explicit data directory, server, tests) the helper lives in the data
// directory.
func localHelperStateDir(config ProductionConfig) string {
	if config.SharedHelperStateDir != "" {
		return config.SharedHelperStateDir
	}
	return filepath.Join(config.DataDir, "durable", "supervisor")
}

// LocalHelperEnv set to "off" (or 0, false, no) keeps local terminals in the
// app process, for hosts where a process that outlives the app is unwanted.
const LocalHelperEnv = "NEXTERM_LOCAL_HELPER"

func localHelperDisabledByEnv(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// onModeChange is called after the local terminal mode was saved.
func registerLocalHelperCommands(dispatcher *ipc.Dispatcher, service *localhelper.Service, database localTerminalModeStore, onModeChange func()) error {
	current := func() localHelperStatusDTO {
		if service == nil {
			return localHelperStatusDTO{State: string(localhelper.StateDisabled), Reason: msg.T("Local terminals do not use the persistent terminal component in this environment")}
		}
		return localHelperStatus(service.Status())
	}
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "local_helper_status", func(context.Context, *ipc.Call, struct{}) (localHelperStatusDTO, error) {
				return current(), nil
			})
		},
		func() error {
			// Restarting ends every session of the outdated helper; the token
			// proves the user approved exactly the helper and count they saw.
			return ipc.Register(dispatcher, "local_helper_restart", func(ctx context.Context, _ *ipc.Call, input localHelperRestartRequest) (localHelperStatusDTO, error) {
				if service == nil {
					return localHelperStatusDTO{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Local terminals do not use the persistent terminal component in this environment"))
				}
				if input.ConsentToken == "" {
					return localHelperStatusDTO{}, ipc.BadParam(msg.New("Missing restart confirmation"))
				}
				if err := service.Restart(ctx, input.ConsentToken); err != nil {
					return localHelperStatusDTO{}, localHelperIPCError(err)
				}
				return current(), nil
			})
		},
		func() error {
			// Ending an unreachable component ends every terminal in it; the
			// token proves the user approved exactly that process and count.
			return ipc.Register(dispatcher, "local_helper_end_unreachable", func(ctx context.Context, _ *ipc.Call, input localHelperRestartRequest) (localHelperStatusDTO, error) {
				if service == nil {
					return localHelperStatusDTO{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Local terminals do not use the persistent terminal component in this environment"))
				}
				if input.ConsentToken == "" {
					return localHelperStatusDTO{}, ipc.BadParam(msg.New("Missing restart confirmation"))
				}
				if err := service.EndUnreachable(ctx, input.ConsentToken); err != nil {
					return localHelperStatusDTO{}, localHelperIPCError(err)
				}
				return current(), nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_helper_mode_get", func(ctx context.Context, _ *ipc.Call, _ struct{}) (localTerminalModeDTO, error) {
				mode, err := localTerminalMode(ctx, database)
				return localTerminalModeDTO{Mode: mode}, err
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_helper_mode_set", func(ctx context.Context, _ *ipc.Call, input localTerminalModeDTO) (localTerminalModeDTO, error) {
				if input.Mode != "durable" && input.Mode != "regular" {
					return localTerminalModeDTO{}, ipc.BadParam(msg.New("The local terminal mode is invalid"))
				}
				if service == nil || database == nil {
					// Without a local helper local terminals are always regular.
					return localTerminalModeDTO{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Local terminals do not use the persistent terminal component in this environment"))
				}
				if err := database.SettingSet(ctx, LocalTerminalModeSettingKey, input.Mode); err != nil {
					return localTerminalModeDTO{}, err
				}
				if onModeChange != nil {
					onModeChange()
				}
				return input, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_helper_retry", func(ctx context.Context, _ *ipc.Call, _ struct{}) (localHelperStatusDTO, error) {
				if service == nil {
					return localHelperStatusDTO{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Local terminals do not use the persistent terminal component in this environment"))
				}
				if err := service.Retry(ctx); err != nil {
					return localHelperStatusDTO{}, localHelperIPCError(err)
				}
				return current(), nil
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func localHelperIPCError(err error) error {
	switch {
	case errors.Is(err, localhelper.ErrStaleConsent):
		return ipc.WrapError(ipc.CodeNeedsConfirm, msg.T("The state of the local persistent terminal component has changed. Confirm again before restarting."), err)
	case errors.Is(err, localhelper.ErrNotOutdated):
		return ipc.WrapError(ipc.CodeBadParam, msg.T("The local persistent terminal component does not need to be restarted right now"), err)
	case errors.Is(err, localhelper.ErrNotSupported), errors.Is(err, localhelper.ErrServiceClosed):
		return ipc.WrapError(ipc.CodeUnsupported, msg.T("The local persistent terminal component is unavailable"), err)
	default:
		return ipc.WrapError(ipc.Code("local_helper_restart_failed"), msg.Sprintf("Failed to restart the local persistent terminal component: %s", err.Error()), err)
	}
}
