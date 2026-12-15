package subagent

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/cloudwego/eino/components/model"
)

func NewProfileModelFactory(manager *profiles.Manager) ModelFactory {
	return func(ctx context.Context) (model.BaseChatModel, error) {
		if manager == nil {
			return nil, errors.New("subagent profile manager is nil")
		}
		if _, ok, err := manager.ActiveProfile(ctx); err != nil {
			return nil, err
		} else if !ok {
			return nil, msg.New("No active AI model configured")
		}
		client, err := manager.ActiveClient(ctx)
		if err != nil {
			return nil, err
		}
		chatModel, _, err := client.BaseChatModel(ctx)
		return chatModel, err
	}
}

func NewProfileModelFactoryByID(manager *profiles.Manager) ProfileModelFactory {
	return func(ctx context.Context, profileID string) (model.BaseChatModel, error) {
		if manager == nil {
			return nil, errors.New("subagent profile manager is nil")
		}
		client, err := manager.ClientFor(ctx, profileID)
		if err != nil {
			return nil, err
		}
		chatModel, _, err := client.BaseChatModel(ctx)
		return chatModel, err
	}
}
