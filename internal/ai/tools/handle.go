package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// TerminalHandle is the stable reference a terminal tab is addressed by in
// tool arguments and results. It binds the tab ID to the session ID it was
// issued for, so resolving it later can tell "gone" (tab vanished) apart
// from "replaced" (the ID now belongs to another session) instead of
// silently addressing a different terminal.
type TerminalHandle struct {
	TabID     string
	SessionID string
}

func (h TerminalHandle) String() string {
	return "t/" + h.TabID + "/" + h.SessionID
}

// ParseTerminalHandle decodes the opaque handle form emitted in tool
// results. Plain tab IDs are not handles and are rejected here.
func ParseTerminalHandle(value string) (TerminalHandle, error) {
	parts := strings.Split(value, "/")
	if len(parts) != 3 || parts[0] != "t" || parts[1] == "" || parts[2] == "" {
		return TerminalHandle{}, invalid(msg.T("Invalid terminal handle format: %q"), value)
	}
	return TerminalHandle{TabID: parts[1], SessionID: parts[2]}, nil
}

// operationID derives the deterministic identifier of an uncertain mutation
// from the job, call, and tool names. It lets a later call or a human
// reference the exact operation when querying a result; it never implies the
// operation ran exactly once.
func operationID(jobID, callID, tool string) string {
	sum := sha256.Sum256([]byte(jobID + "\x00" + callID + "\x00" + tool))
	return "op-" + hex.EncodeToString(sum[:8])
}

// resolveHandle verifies the handle against the live tab set: the tab must
// still exist (gone only on a verified not-found; transient, forbidden, and
// internal errors propagate as themselves) and must still belong to the
// session the handle was issued for (replaced otherwise). It never falls
// back to addressing a different terminal.
func (r *Registry) resolveHandle(ctx context.Context, handle TerminalHandle) (string, error) {
	terminal, ok := r.deps.Terminal.(TabSessionTerminal)
	if !ok {
		if r.deps.TabSession == nil {
			return "", msg.New("The terminal service does not support handle resolution")
		}
		sessionID := r.deps.TabSession(handle.TabID)
		if sessionID == "" {
			return "", ErrTerminalGone
		}
		if sessionID != handle.SessionID {
			return "", ErrTerminalReplaced
		}
		return handle.TabID, nil
	}
	sessionID, err := terminal.TabSession(ctx, handle.TabID)
	if err != nil {
		if errors.Is(err, session.ErrTabNotFound) {
			return "", ErrTerminalGone
		}
		return "", err
	}
	if sessionID == "" {
		return "", ErrTerminalGone
	}
	if sessionID != handle.SessionID {
		return "", ErrTerminalReplaced
	}
	return handle.TabID, nil
}

const (
	terminalListDefaultLimit = 50
	terminalListMaxLimit     = 200
)

func (r *Registry) terminalList(ctx context.Context, jobID string, scope Scope, raw []byte) Output {
	var args struct {
		Cursor string `json:"cursor"`
		Limit  int    `json:"limit"`

		SessionID     string `json:"session_id"`
		IncludeExited bool   `json:"include_exited"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if args.Limit == 0 {
		args.Limit = terminalListDefaultLimit
	}
	if args.Limit < 1 || args.Limit > terminalListMaxLimit {
		return Fail(invalid(msg.T("limit must be between 1 and %d"), terminalListMaxLimit))
	}
	listing, ok := r.deps.Terminal.(ListTabsTerminal)
	if !ok {
		return Fail(msg.New("This terminal does not support listing tabs"))
	}
	tabs, err := listing.ListTerminalTabs(ctx)
	if err != nil {
		return Fail(err)
	}
	if args.SessionID != "" {
		narrowed := tabs[:0:0]
		for _, tab := range tabs {
			if tab.SessionID == args.SessionID {
				narrowed = append(narrowed, tab)
			}
		}
		tabs = narrowed
	}
	hidden := 0
	if !args.IncludeExited {
		live := tabs[:0:0]
		for _, tab := range tabs {
			if tab.Exited {
				hidden++
				continue
			}
			live = append(live, tab)
		}
		tabs = live
	}
	sort.Slice(tabs, func(i, j int) bool { return tabs[i].TabID < tabs[j].TabID })
	total := len(tabs)
	start := 0
	if args.Cursor != "" {
		start = sort.Search(len(tabs), func(i int) bool { return tabs[i].TabID > args.Cursor })
	}
	page := tabs[start:]
	if len(page) > args.Limit {
		page = page[:args.Limit]
	}
	next := ""
	if start+len(page) < total && len(page) > 0 {
		next = page[len(page)-1].TabID
	}
	var output strings.Builder
	fmt.Fprintf(&output, msg.T("%d terminal tabs in total, %d on this page"), total, len(page))
	if next != "" {
		fmt.Fprintf(&output, msg.T("; next page cursor=%s"), next)
	}
	if hidden > 0 {
		fmt.Fprintf(&output, msg.T("\n%d more exited tabs are hidden; use include_exited=true to view them"), hidden)
	}
	state := r.state(jobID)
	outside := false
	for _, tab := range page {
		if access := terminalAccess(state, scope, tab); access == "outside_scope" {
			outside = true
		}
	}
	if outside {
		output.WriteString(msg.T("\nTerminals marked outside_scope are outside the current AI session scope and cannot be read or written; the user must reference them with @ in the input box before they can be read. Terminals marked read_only were referenced by the user with @ and can only be read with read_screen/wait_for"))
	}
	for _, tab := range page {
		line := "\n" + tab.Handle
		fmt.Fprintf(&output, "%s kind=%s", line, orUnknown(tab.Kind))
		if tab.AssetID != "" {
			fmt.Fprintf(&output, " asset=%s", tab.AssetID)
		}
		if tab.Title != "" {
			fmt.Fprintf(&output, " title=%q", tab.Title)
		}
		if tab.CWD != "" {
			fmt.Fprintf(&output, " cwd=%q", tab.CWD)
		}
		if tab.Durable {
			output.WriteString(" durable")
		}
		if tab.Exited {
			output.WriteString(" exited")
		}
		if access := terminalAccess(state, scope, tab); access != "" {
			output.WriteString(" " + access)
		}
	}
	return Output{OK: true, Text: output.String(), Terminals: append([]TerminalBrief(nil), page...)}
}

// terminalAccess labels how the current job may address a listed tab: empty
// for read-write targets (the current session or a tab this job created),
// read_only for @-referenced tabs, outside_scope otherwise.
func terminalAccess(state *jobState, scope Scope, tab TerminalBrief) string {
	if scope.Console() {
		// The console addresses every owner-visible tab by explicit handle; each
		// write still asks for its own confirmation.
		return ""
	}
	if scope.SessionID != "" && tab.SessionID == scope.SessionID {
		return ""
	}
	if sessionID, ok := state.createdTab(tab.TabID); ok && sessionID == tab.SessionID {
		return ""
	}
	if sessionID, ok := state.referencedTab(tab.TabID); ok && sessionID == tab.SessionID {
		return "read_only"
	}
	return "outside_scope"
}

func orUnknown(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

// operationResult queries the durable, owner-scoped outcome ledger for one
// operation's recorded outcome: its state, failure stage, residual session
// or resource, error, and the recorded result payload — the pre-retry
// answer for an uncertain mutation.
func (r *Registry) operationResult(ctx context.Context, scope Scope, raw []byte) Output {
	var args struct {
		OperationID string `json:"operation_id"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if strings.TrimSpace(args.OperationID) == "" {
		return Fail(invalid("%s", msg.T("operation_id cannot be empty")))
	}
	if r.deps.DurableOutcomes == nil {
		return Fail(msg.New("The result query is not configured"))
	}
	record, err := r.deps.DurableOutcomes.OutcomeResult(ctx, args.OperationID)
	if err != nil {
		var appErr *ipc.Error
		if errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound {
			// A missing record is not evidence that the operation never ran: it may predate recording, still be in
			// progress, or have lost its record write.
			return Fail(msg.Errorf("Operation %s has no record: it was not recorded or is still running, which does not mean it never ran; check the actual state (screen, files, processes) before deciding whether to retry", args.OperationID))
		}
		return Fail(err)
	}
	var detail strings.Builder
	fmt.Fprintf(&detail, msg.T("Operation %s: state=%s kind=%s"), record.OperationID, record.State, record.Kind)
	if record.FailureStage != "" {
		fmt.Fprintf(&detail, msg.T(", failed stage=%s"), record.FailureStage)
	}
	if record.ResidualSessionID != "" {
		fmt.Fprintf(&detail, msg.T(", leftover session session_id=%s (not cleaned up automatically)"), record.ResidualSessionID)
	}
	if record.ResidualResource != "" {
		fmt.Fprintf(&detail, msg.T(", leftover resource=%s"), record.ResidualResource)
	}
	if record.Error != "" {
		fmt.Fprintf(&detail, msg.T(", error=%s"), record.Error)
	}
	if len(record.Result) > 0 && string(record.Result) != "{}" {
		detail.WriteString(msg.Sprintf(", result=%s", string(record.Result)))
	}
	return OK(detail.String())
}

// tabDetail reads the optional per-tab identity detail for read_screen
// headers and context injection; the zero detail degrades silently.
func (r *Registry) tabDetail(ctx context.Context, tabID string) TabDetail {
	if terminal, ok := r.deps.Terminal.(TabDetailTerminal); ok {
		detail, err := terminal.TabDetail(ctx, tabID)
		if err == nil {
			return detail
		}
	}
	return TabDetail{}
}
