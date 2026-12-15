package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/app"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// guardGrantMutation requires an account or explicit Open identity; target ownership is enforced by Grants.
func (r *Runner) guardGrantMutation(ctx context.Context) error {
	if !r.config.ServerMode {
		return nil
	}
	if _, ok := ipc.UserIDFromContext(ctx); ok || owner.OpenAccess(ctx) {
		return nil
	}
	return ipc.NewError(ipc.CodeForbidden, msg.T("The AI request has no account identity"))
}

func channelStreamFactory(call *ipc.Call) StreamFactory {
	if call == nil || call.Channel.ID == "" {
		return nil
	}
	base := ResilientIPCStreamFactory(call.Streams)
	return func(ctx context.Context, _, jobID string) (Stream, error) {
		return base(ctx, call.Channel.ID, jobID)
	}
}

func Module(runner *Runner) app.Module {
	return app.Module{Name: "ai-agent", RegisterCommands: runner.RegisterCommands, Component: runnerComponent{runner: runner}}
}

func agentIPCError(err error) error {
	if err == nil {
		return nil
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return err
	}
	switch {
	case errors.Is(err, ErrJobNotFound):
		return ipc.WrapError(ipc.CodeNotFound, ErrJobNotFound.Error(), err)
	case errors.Is(err, ErrJobForbidden):
		return ipc.WrapError(ipc.CodeForbidden, ErrJobForbidden.Error(), err)
	case errors.Is(err, ErrConfirmationStale):
		return ipc.WrapError(ipc.CodeBadParam, ErrConfirmationStale.Error(), err)
	case errors.Is(err, ErrInvalidConfirmation):
		return ipc.WrapError(ipc.CodeBadParam, ErrInvalidConfirmation.Error(), err)
	case errors.Is(err, ErrSteerQueueFull):
		return ipc.WrapError(ipc.CodeBadParam, ErrSteerQueueFull.Error(), err)
	}
	switch {
	case errors.Is(err, guard.ErrGrantKindsRequired),
		errors.Is(err, guard.ErrInvalidGrantKind),
		errors.Is(err, guard.ErrGrantDeviceRequired),
		errors.Is(err, guard.ErrRuleDeviceRequired),
		errors.Is(err, guard.ErrRuleActionUnsupported),
		errors.Is(err, guard.ErrRulePathRequired),
		errors.Is(err, guard.ErrRulePathUnsupported),
		errors.Is(err, guard.ErrRuleScopeRequired),
		errors.Is(err, guard.ErrRuleScopeUnsupported),
		errors.Is(err, guard.ErrRuleExpiryInvalid),
		errors.Is(err, guard.ErrRuleIDRequired),
		errors.Is(err, guard.ErrDeviceModeInvalid),
		errors.Is(err, guard.ErrDeviceModeDeviceRequired):
		return ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	}
	switch err.Error() {
	case "AI supplementary instructions cannot be empty",
		"Only user messages can be edited",
		"The current host cannot be identified, so its mode cannot be set separately; reconnect and try again",
		"Missing configuration":
		return ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	case "The message does not exist":
		return ipc.WrapError(ipc.CodeNotFound, err.Error(), err)
	case "AI conversation store is not configured", "The AI conversation store does not support message truncation", "Permission settings are not configured", "Device authorization is not configured":
		return ipc.WrapError(ipc.CodeUnsupported, err.Error(), err)
	default:
		return err
	}
}

func (r *Runner) RegisterCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.RegisterNested(dispatcher, "ai_chat", func(ctx context.Context, call *ipc.Call, args ChatArgs) (StartResponse, error) {
				args.ChannelID = call.Channel.ID
				return r.Start(ctx, args, ResilientIPCStreamFactory(call.Streams))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_cancel", func(ctx context.Context, _ *ipc.Call, args struct {
				JobID string `json:"jobId"`
			}) (any, error) {
				return nil, agentIPCError(r.CancelContext(ctx, args.JobID))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_conversation_compact", func(ctx context.Context, _ *ipc.Call, args struct {
				ConversationID string `json:"conversationId"`
			}) (CompactResult, error) {
				result, err := r.CompactConversation(ctx, args.ConversationID)
				return result, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_steer", func(ctx context.Context, _ *ipc.Call, args struct {
				JobID   string `json:"jobId"`
				Message string `json:"message"`
			}) (any, error) {
				return nil, agentIPCError(r.SteerContext(ctx, args.JobID, args.Message))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_edit_resend", func(ctx context.Context, _ *ipc.Call, args struct {
				ConversationID string `json:"conversationId"`
				MessageID      string `json:"messageId"`
			}) (any, error) {
				return nil, agentIPCError(r.EditResend(ctx, args.ConversationID, args.MessageID))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_conversation_retitle", func(ctx context.Context, _ *ipc.Call, args struct {
				ConversationID string `json:"conversationId"`
			}) (string, error) {
				return r.RetitleConversation(ctx, args.ConversationID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_confirm", func(ctx context.Context, call *ipc.Call, args Confirmation) (any, error) {
				return nil, agentIPCError(r.ConfirmStreamContext(ctx, args, channelStreamFactory(call)))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_answer", func(ctx context.Context, call *ipc.Call, args Answer) (any, error) {
				return nil, agentIPCError(r.AnswerStreamContext(ctx, args, channelStreamFactory(call)))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_get", func(ctx context.Context, _ *ipc.Call, args struct {
				JobID string `json:"jobId"`
			}) (RunDTO, error) {
				return r.RunGet(ctx, args.JobID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_list", func(ctx context.Context, _ *ipc.Call, args struct {
				ConversationID string `json:"conversationId"`
				Limit          int    `json:"limit"`
			}) ([]RunDTO, error) {
				return r.RunList(ctx, args.ConversationID, args.Limit)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_history", func(ctx context.Context, _ *ipc.Call, args struct {
				ConversationID string `json:"conversationId"`
				Filter         string `json:"filter"`
				Cursor         string `json:"cursor"`
				Limit          int    `json:"limit"`
			}) (RunHistoryPage, error) {
				return r.RunHistory(ctx, args.ConversationID, args.Filter, args.Cursor, args.Limit)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_recovery_summary", func(ctx context.Context, _ *ipc.Call, args struct {
				ConversationID string `json:"conversationId"`
			}) (*ConversationRecoverySummary, error) {
				return r.ConversationRecoverySummary(ctx, args.ConversationID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_events", func(ctx context.Context, _ *ipc.Call, args struct {
				JobID    string `json:"jobId"`
				AfterSeq uint64 `json:"afterSeq"`
				Limit    int    `json:"limit"`
			}) ([]json.RawMessage, error) {
				return r.RunEventsLimit(ctx, args.JobID, args.AfterSeq, args.Limit)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_hitl_snapshot", func(ctx context.Context, _ *ipc.Call, args struct {
				JobID string `json:"jobId"`
			}) (any, error) {
				return r.HITLSnapshotContext(ctx, args.JobID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_hitl_events", func(ctx context.Context, _ *ipc.Call, args struct {
				JobID    string `json:"jobId"`
				AfterSeq uint64 `json:"afterSeq"`
			}) (any, error) {
				return r.HITLEventsContext(ctx, args.JobID, args.AfterSeq)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_get_permission", func(ctx context.Context, _ *ipc.Call, args struct {
				Scope tools.Scope `json:"scope"`
			}) (guard.Config, error) {
				if r.config.Permissions == nil {
					return guard.Config{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Permission settings are not configured"))
				}
				config, err := r.config.Permissions.Get(ctx)
				if err != nil {
					return guard.Config{}, agentIPCError(err)
				}
				config, err = r.config.Permissions.WithDeviceMode(ctx, config, tools.ResolveGrantDeviceID(ctx, r.config.Tools, args.Scope))
				return config, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_set_permission", func(ctx context.Context, _ *ipc.Call, args struct {
				Config *guard.Config `json:"config"`
				Scope  tools.Scope   `json:"scope"`
				// HostOnly stores config.mode as an explicit override for the scope's host only.
				HostOnly bool `json:"hostOnly,omitempty"`
				// FollowGlobal removes the scope's host override.
				FollowGlobal bool `json:"followGlobal,omitempty"`
			}) (PermissionState, error) {
				if r.config.Permissions == nil {
					return PermissionState{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Permission settings are not configured"))
				}
				if args.HostOnly || args.FollowGlobal {
					if args.HostOnly && args.FollowGlobal {
						return PermissionState{}, ipc.NewError(ipc.CodeBadParam, msg.T("hostOnly and followGlobal cannot be used together"))
					}
					deviceID := tools.ResolveGrantDeviceID(ctx, r.config.Tools, args.Scope)
					if deviceID == "" {
						return PermissionState{}, ipc.NewError(ipc.CodeBadParam, msg.T("The current host cannot be identified, so its mode cannot be set separately; reconnect and try again"))
					}
					mode := guard.Mode("")
					if args.HostOnly {
						if args.Config == nil {
							return PermissionState{}, ipc.NewError(ipc.CodeBadParam, msg.T("Missing configuration"))
						}
						mode = args.Config.Mode
					}
					if err := r.config.Permissions.SetDeviceMode(ctx, deviceID, mode); err != nil {
						return PermissionState{}, agentIPCError(err)
					}
					state, err := r.permissionState(ctx, args.Scope)
					return state, agentIPCError(err)
				}
				// Without hostOnly the configuration is the global one, whatever
				// terminal the panel is opened on: a host override is never created
				// implicitly.
				if args.Config == nil {
					return PermissionState{}, ipc.NewError(ipc.CodeBadParam, msg.T("Missing configuration"))
				}
				if err := r.config.Permissions.Set(ctx, *args.Config); err != nil {
					return PermissionState{}, agentIPCError(err)
				}
				state, err := r.permissionState(ctx, args.Scope)
				return state, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_permission_state", func(ctx context.Context, _ *ipc.Call, args struct {
				Scope tools.Scope `json:"scope"`
			}) (PermissionState, error) {
				if r.config.Permissions == nil {
					return PermissionState{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Permission settings are not configured"))
				}
				state, err := r.permissionState(ctx, args.Scope)
				return state, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_settings_get", func(ctx context.Context, _ *ipc.Call, _ struct{}) (RunSettings, error) {
				return r.RunSettings(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_run_settings_set", func(ctx context.Context, _ *ipc.Call, input RunSettingsInput) (RunSettings, error) {
				return r.SetRunSettings(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_grant_list", func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]guard.DeviceGrant, error) {
				if r.config.Grants == nil {
					return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Device authorization is not configured"))
				}
				grants, err := r.config.Grants.List(ctx)
				return grants, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_grant_set", func(ctx context.Context, _ *ipc.Call, args struct {
				DeviceID string   `json:"deviceId"`
				Kinds    []string `json:"kinds"`
			}) (guard.DeviceGrant, error) {
				if err := r.guardGrantMutation(ctx); err != nil {
					return guard.DeviceGrant{}, agentIPCError(err)
				}
				if r.config.Grants == nil {
					return guard.DeviceGrant{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Device authorization is not configured"))
				}
				kinds, err := guard.ParseGrantKinds(args.Kinds)
				if err != nil {
					return guard.DeviceGrant{}, agentIPCError(err)
				}
				grant, err := r.config.Grants.Grant(ctx, args.DeviceID, kinds)
				return grant, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_grant_revoke", func(ctx context.Context, _ *ipc.Call, args struct {
				DeviceID string `json:"deviceId"`
			}) (any, error) {
				if err := r.guardGrantMutation(ctx); err != nil {
					return nil, agentIPCError(err)
				}
				if r.config.Grants == nil {
					return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Device authorization is not configured"))
				}
				return nil, agentIPCError(r.config.Grants.Revoke(ctx, args.DeviceID))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_grant_rule_list", func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]guard.GrantRule, error) {
				if r.config.Grants == nil {
					return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Device authorization is not configured"))
				}
				rules, err := r.config.Grants.Rules(ctx)
				return rules, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_grant_rule_set", func(ctx context.Context, _ *ipc.Call, args struct {
				DeviceID  string `json:"deviceId"`
				Action    string `json:"action"`
				Path      string `json:"path"`
				ExpiresAt int64  `json:"expiresAt"`
				// Unattended lets scheduled runs use the rule; only path rules
				// can be created through IPC.
				Unattended bool `json:"unattended"`
			}) (guard.GrantRule, error) {
				if err := r.guardGrantMutation(ctx); err != nil {
					return guard.GrantRule{}, agentIPCError(err)
				}
				if r.config.Grants == nil {
					return guard.GrantRule{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Device authorization is not configured"))
				}
				var expiresAt time.Time
				if args.ExpiresAt != 0 {
					expiresAt = time.UnixMilli(args.ExpiresAt)
				}
				rule, err := r.config.Grants.AddRule(ctx, args.DeviceID, args.Action, args.Path, guard.RuleScope{Unattended: args.Unattended}, expiresAt)
				return rule, agentIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_grant_rule_revoke", func(ctx context.Context, _ *ipc.Call, args struct {
				ID string `json:"id"`
			}) (any, error) {
				if err := r.guardGrantMutation(ctx); err != nil {
					return nil, agentIPCError(err)
				}
				if r.config.Grants == nil {
					return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Device authorization is not configured"))
				}
				return nil, agentIPCError(r.config.Grants.RevokeRule(ctx, args.ID))
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	if r.config.Memory != nil {
		if err := r.registerMemoryCommands(dispatcher); err != nil {
			return err
		}
	}
	return nil
}
