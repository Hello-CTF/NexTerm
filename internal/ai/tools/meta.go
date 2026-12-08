package tools

import (
	"context"
	"fmt"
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
		return Fail(invalid("limit 必须在 1-%d 之间", listAssetsMaxLimit))
	}
	if r.deps.ListAssets == nil {
		return Fail(fmt.Errorf("资产服务未配置"))
	}
	assets, err := r.deps.ListAssets(ctx)
	if err != nil {
		return Fail(err)
	}
	filtered := filterAssets(assets, args)
	if len(filtered) == 0 {
		if len(assets) == 0 {
			return OK("没有资产")
		}
		return OK("没有符合条件的资产")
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
		fmt.Fprintf(&output, "共 %d 个符合条件的资产，仅显示前 %d 个；请用 query、tags、kind 缩小范围\n", total, len(filtered))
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
		return Fail(invalid("question 不能为空"))
	}
	for i := range args.Options {
		args.Options[i] = strings.TrimSpace(args.Options[i])
		if args.Options[i] == "" {
			return Fail(invalid("选项不能为空"))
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
		return Fail(invalid("todos 最多 50 项"))
	}
	var output strings.Builder
	for i := range args.Todos {
		args.Todos[i].Content = strings.TrimSpace(args.Todos[i].Content)
		if args.Todos[i].Content == "" {
			return Fail(invalid("待办内容不能为空"))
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
			return Fail(invalid("未知待办状态 %s", args.Todos[i].Status))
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
		return Fail(invalid("plan 不能为空"))
	}
	r.state(jobID).setPlan(args.Plan)
	return Output{OK: true, Text: "计划已提交，请等待用户审核；不会自动执行。", Plan: args.Plan}
}
