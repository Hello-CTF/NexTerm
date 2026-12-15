package tools

import (
	"context"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strings"
)

const (
	listAssetsDefaultLimit = 100
	listAssetsMaxLimit     = 500
)

func (r *Registry) listAssets(ctx context.Context, raw []byte) Output {
	var args ListAssetsArgs
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if args.Limit == 0 {
		args.Limit = listAssetsDefaultLimit
	}
	if args.Limit < 1 || args.Limit > listAssetsMaxLimit {
		return Fail(invalid(msg.T("limit must be between 1 and %d"), listAssetsMaxLimit))
	}
	if r.deps.ListAssets == nil {
		return Fail(msg.Errorf("The asset service is not configured"))
	}
	assets, err := r.deps.ListAssets(ctx)
	if err != nil {
		return Fail(err)
	}
	filtered := filterAssets(assets, args)
	if len(filtered) == 0 {
		if len(assets) == 0 {
			return OK(msg.T("No assets"))
		}
		return OK(msg.T("No matching assets"))
	}
	total := len(filtered)
	if total > args.Limit {
		filtered = filtered[:args.Limit]
	}
	var output strings.Builder
	for _, asset := range filtered {
		fmt.Fprintf(&output, "%s [%s] %s %s", asset.Name, asset.Kind, asset.Host, asset.Username)
		if asset.ID != "" {
			fmt.Fprintf(&output, " (asset_id=%s)", asset.ID)
		}
		if asset.Tags != "" {
			fmt.Fprintf(&output, " tags=%q", asset.Tags)
		}
		output.WriteByte('\n')
	}
	if total > len(filtered) {
		fmt.Fprintf(&output, msg.T("%d matching assets in total, showing only the first %d; narrow the range with query, tags or kind\n"), total, len(filtered))
	}
	text, truncated := capText(output.String())
	return Output{OK: true, Text: text, Truncated: truncated}
}

// filterAssets applies the list_assets filters: kind exactly, tags all (exact,
// case-insensitive) and query as a case-insensitive substring of the name, host
// or username.
func filterAssets(assets []Asset, args ListAssetsArgs) []Asset {
	query := strings.ToLower(strings.TrimSpace(args.Query))
	kind := strings.ToLower(strings.TrimSpace(args.Kind))
	wanted := normalizeTags(args.Tags)
	if query == "" && kind == "" && len(wanted) == 0 {
		return assets
	}
	result := make([]Asset, 0, len(assets))
	for _, asset := range assets {
		if kind != "" && strings.ToLower(asset.Kind) != kind {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(asset.Name), query) &&
			!strings.Contains(strings.ToLower(asset.Host), query) && !strings.Contains(strings.ToLower(asset.Username), query) {
			continue
		}
		if len(wanted) > 0 && !hasAllTags(asset.Tags, wanted) {
			continue
		}
		result = append(result, asset)
	}
	return result
}

func hasAllTags(raw string, wanted []string) bool {
	have := map[string]bool{}
	for _, tag := range strings.Split(raw, ",") {
		have[strings.ToLower(strings.TrimSpace(tag))] = true
	}
	for _, tag := range wanted {
		if !have[strings.ToLower(tag)] {
			return false
		}
	}
	return true
}

func askUser(raw []byte) Output {
	var args Question
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	args.Question = strings.TrimSpace(args.Question)
	if args.Question == "" {
		return Fail(invalid("%s", msg.T("question cannot be empty")))
	}
	for i := range args.Options {
		args.Options[i] = strings.TrimSpace(args.Options[i])
		if args.Options[i] == "" {
			return Fail(invalid("%s", msg.T("The options cannot be empty")))
		}
	}
	return Output{OK: true, Question: &args}
}

func (r *Registry) todoWrite(jobID string, raw []byte) Output {
	var args struct {
		Todos []TodoItem `json:"todos"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if len(args.Todos) > 50 {
		return Fail(invalid("%s", msg.T("todos allows at most 50 items")))
	}
	var output strings.Builder
	for i := range args.Todos {
		args.Todos[i].Content = strings.TrimSpace(args.Todos[i].Content)
		if args.Todos[i].Content == "" {
			return Fail(invalid("%s", msg.T("The to-do content cannot be empty")))
		}
		if args.Todos[i].Status == "" {
			args.Todos[i].Status = "pending"
		}
		mark := "[ ]"
		switch args.Todos[i].Status {
		case "pending":
		case "in_progress":
			mark = "[~]"
		case "completed":
			mark = "[x]"
		default:
			return Fail(invalid(msg.T("Unknown to-do status %s"), args.Todos[i].Status))
		}
		fmt.Fprintf(&output, "%s %s\n", mark, args.Todos[i].Content)
	}
	r.state(jobID).setTodos(args.Todos)
	return Output{OK: true, Text: output.String(), Todos: append([]TodoItem{}, args.Todos...)}
}

func (r *Registry) exitPlanMode(jobID string, raw []byte) Output {
	var args struct {
		Plan string `json:"plan"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	args.Plan = strings.TrimSpace(args.Plan)
	if args.Plan == "" {
		return Fail(invalid("%s", msg.T("plan cannot be empty")))
	}
	r.state(jobID).setPlan(args.Plan)
	return Output{OK: true, Text: msg.T("The plan has been submitted. Wait for the user to review it; it will not run automatically."), Plan: args.Plan}
}
