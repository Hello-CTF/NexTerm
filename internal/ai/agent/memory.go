package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

const (
	memorySaveTool   = "memory_save"
	memoryListTool   = "memory_list"
	memoryRecallTool = "memory_recall"
	memoryForgetTool = "memory_forget"
)

const memoryRecallMaxBytes = 16 << 10

const (
	memoryListMaxEntries = 64
	memoryListMaxBytes   = 8 << 10
)

type memorySaveArgs struct {
	Topic   string `json:"topic" jsonschema:"required" jsonschema_description:"Topic the memory is filed under"`
	Content string `json:"content" jsonschema:"required" jsonschema_description:"The memory text; must not contain secrets"`
}

type memoryListArgs struct {
	Topic string `json:"topic,omitempty" jsonschema_description:"Only list memories filed under this topic (default all topics)"`
}

type memoryRecallArgs struct {
	IDs []string `json:"ids" jsonschema:"required" jsonschema_description:"Memory IDs from memory_list to read in full"`
}

type memoryForgetArgs struct {
	ID              string `json:"id" jsonschema:"required" jsonschema_description:"Memory ID to delete"`
	ExpectedVersion uint64 `json:"expectedVersion" jsonschema:"required" jsonschema_description:"Version of that memory as last listed or recalled; a mismatch rejects the delete"`
}

func (r *Runner) memoryScope(ctx context.Context) (memory.Scope, error) {
	if r.config.MemoryScopeFor != nil {
		return r.config.MemoryScopeFor(ctx)
	}
	return r.config.MemoryScope, nil
}

func (r *Runner) memoryTools(ctx context.Context, planMode bool) ([]tool.BaseTool, error) {
	if r.config.Memory == nil || planMode {
		return nil, nil
	}
	scope, err := r.memoryScope(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := r.config.Memory.Settings(ctx, scope)
	if err != nil {
		return nil, err
	}
	if !settings.ToolsEnabled {
		return nil, nil
	}
	store := r.config.Memory
	makers := []func() (tool.InvokableTool, error){
		func() (tool.InvokableTool, error) {
			return utils.InferTool(memorySaveTool, "Write one long-term operational memory into the semantic memory store (filed by topic; a secret check runs before writing).", func(ctx context.Context, input memorySaveArgs) (tools.Output, error) {
				return tools.Guarded(ctx, memorySaveTool, func() (tools.Output, error) {
					return memorySaveOutput(ctx, store, scope, input), nil
				})
			})
		},
		func() (tool.InvokableTool, error) {
			return utils.InferTool(memoryListTool, "List the catalog of long-term semantic memories (topic, ID, version), filterable by topic; entry count and bytes are capped, and anything beyond the caps is omitted and marked.", func(ctx context.Context, input memoryListArgs) (tools.Output, error) {
				return tools.Guarded(ctx, memoryListTool, func() (tools.Output, error) {
					return memoryListOutput(ctx, store, scope, input), nil
				})
			})
		},
		func() (tool.InvokableTool, error) {
			return utils.InferTool(memoryRecallTool, "Read the full content of a long-term semantic memory by ID.", func(ctx context.Context, input memoryRecallArgs) (tools.Output, error) {
				return tools.Guarded(ctx, memoryRecallTool, func() (tools.Output, error) {
					return memoryRecallOutput(ctx, store, scope, input), nil
				})
			})
		},
		func() (tool.InvokableTool, error) {
			return utils.InferTool(memoryForgetTool, "Delete one long-term semantic memory by ID and version (a version mismatch is rejected).", func(ctx context.Context, input memoryForgetArgs) (tools.Output, error) {
				return tools.Guarded(ctx, memoryForgetTool, func() (tools.Output, error) {
					return memoryForgetOutput(ctx, store, scope, input), nil
				})
			})
		},
	}
	result := make([]tool.BaseTool, 0, len(makers))
	for _, makeTool := range makers {
		current, err := makeTool()
		if err != nil {
			return nil, err
		}
		result = append(result, current)
	}
	return result, nil
}

func memorySaveOutput(ctx context.Context, store *memory.Store, scope memory.Scope, input memorySaveArgs) tools.Output {
	entry, err := store.Create(ctx, scope, memory.CreateInput{Topic: input.Topic, Content: input.Content, Secrets: memory.SecretReject})
	if err != nil {
		if errors.Is(err, memory.ErrSensitiveContent) {
			return tools.Fail(msg.New("The content appears to contain secrets (such as assignments of password, token or api_key) and was refused; remove the secrets and try again"))
		}
		return tools.Fail(err)
	}
	text := msg.Sprintf("Saved memory %s (topic %s, version %d)", entry.ID, entry.Topic, entry.Version)
	return tools.OK(text)
}

func memoryListOutput(ctx context.Context, store *memory.Store, scope memory.Scope, input memoryListArgs) tools.Output {
	index, err := store.Index(ctx, scope)
	if err != nil {
		return tools.Fail(err)
	}

	var builder strings.Builder
	bytes := 0
	count := 0
	omitted := 0
	for _, topic := range index {
		if input.Topic != "" && topic.Topic != input.Topic {
			continue
		}
		for _, entry := range topic.Entries {
			marker := ""
			if entry.Redacted {
				marker = msg.T(" [masked]")
			}
			line := fmt.Sprintf("%s\t%s\tv%d%s\n", topic.Topic, entry.ID, entry.Version, marker)
			if count >= memoryListMaxEntries || bytes+len(line) > memoryListMaxBytes {
				omitted++
				continue
			}
			builder.WriteString(line)
			bytes += len(line)
			count++
		}
	}
	if count == 0 && omitted == 0 {
		if input.Topic != "" {
			return tools.OK(msg.T(" (no memories under this topic)"))
		}
		return tools.OK(msg.T(" (the memory store is empty)"))
	}
	text := builder.String()
	if omitted > 0 {
		text += msg.Sprintf("[%d items omitted]\n", omitted)
	}
	return tools.OK(text)
}

func memoryRecallOutput(ctx context.Context, store *memory.Store, scope memory.Scope, input memoryRecallArgs) tools.Output {
	if len(input.IDs) == 0 {
		return tools.Fail(msg.New("ids cannot be empty"))
	}
	var builder, modelBuilder strings.Builder
	redactions := 0
	for _, id := range input.IDs {
		entry, err := store.Get(ctx, scope, id)
		if err != nil {
			if errors.Is(err, memory.ErrNotFound) {
				return tools.Fail(msg.Errorf("Memory %s does not exist", id))
			}
			return tools.Fail(err)
		}

		content, redacted := memory.RedactText(entry.Content)
		marker := ""
		modelMarker := ""
		if entry.Redacted || redacted {
			marker = msg.T(" [masked]")
			modelMarker = " [redacted]"
		}
		if redacted {
			redactions++
		}
		fmt.Fprintf(&builder, msg.T("— %s (topic %s, version %d%s)\n%s\n"), entry.ID, entry.Topic, entry.Version, marker, content)
		fmt.Fprintf(&modelBuilder, "- %s (topic %s, version %d%s)\n%s\n", entry.ID, entry.Topic, entry.Version, modelMarker, content)
	}
	text, cut := prefixBytes(builder.String(), memoryRecallMaxBytes)
	modelText, modelCut := prefixBytes(modelBuilder.String(), memoryRecallMaxBytes)
	if redactions > 0 {
		text += msg.Sprintf("\n[%d items contained suspected secrets and were masked]", redactions)
		modelText += fmt.Sprintf("\n[%d entries contained suspected secrets and were redacted]", redactions)
	}
	if cut {
		text += msg.T("\n[Output truncated]")
	}
	if cut || modelCut {
		modelText += "\n[output truncated]"
	}
	return tools.Output{OK: true, Text: text, ModelText: modelText, Truncated: cut}
}

func memoryForgetOutput(ctx context.Context, store *memory.Store, scope memory.Scope, input memoryForgetArgs) tools.Output {
	if err := store.Delete(ctx, scope, input.ID, input.ExpectedVersion); err != nil {
		var conflict *memory.VersionConflictError
		if errors.As(err, &conflict) {
			return tools.Fail(msg.Errorf("Version conflict for memory %s (expected %d, actual %d). Refresh and try again.", conflict.ID, conflict.Expected, conflict.Actual))
		}
		if errors.Is(err, memory.ErrNotFound) {
			return tools.Fail(msg.Errorf("Memory %s does not exist", input.ID))
		}
		return tools.Fail(err)
	}
	return tools.OK(msg.Sprintf("Deleted memory %s", input.ID))
}
