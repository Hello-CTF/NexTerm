package sync

import (
	"context"
	"sort"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// CommandCollectKindObjects returns the local payloads of one kind that the browser collects generically.
const CommandCollectKindObjects = "sync_collect_kind_objects"

type CollectKindObjectsRequest struct {
	Kind string `json:"kind"`
	// RevealSecrets asks for the plaintext secrets of a kind that holds them (voice_profile), as revealSecrets does
	// for AI model profiles: they are attached only while the vault is unlocked.
	RevealSecrets bool `json:"revealSecrets,omitempty"`
}

// CollectKindObject is one local object in its canonical payload form: the browser seals Payload as is,
// so its hash and revision match what the Go engine produces for the same object.
type CollectKindObject struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	UpdatedAt int64  `json:"updatedAt"`
	// Payload is empty when the object holds a secret that was not revealed; SecretState says why.
	Payload string `json:"payload"`
	// SecretSet and SecretState follow the AI model profile collect: an object with a secret carries "revealed",
	// "withheld", "locked", "unavailable" or "error", and only a revealed one has a payload.
	SecretSet   bool   `json:"secretSet,omitempty"`
	SecretState string `json:"secretState,omitempty"`
}

// CollectKindObjectsResult carries the collected objects and the warnings of objects left out.
type CollectKindObjectsResult struct {
	Objects  []CollectKindObject `json:"objects"`
	Warnings []string            `json:"warnings"`
}

// CollectKindObjects collects the caller's objects of a kind registered for generic browser collection,
// sorted by ID. The browser filters optional kinds itself; a kind holding secrets is also gated here by the
// account's switch, and its secrets are revealed only on request with the vault unlocked.
func (s *Service) CollectKindObjects(ctx context.Context, request CollectKindObjectsRequest) (CollectKindObjectsResult, error) {
	spec, ok := lookupKind(request.Kind)
	if !ok || !spec.browserCollect {
		return CollectKindObjectsResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("This sync object kind does not support generic collection"))
	}
	empty := CollectKindObjectsResult{Objects: []CollectKindObject{}, Warnings: []string{}}
	userID, _ := UserIDFromContext(ctx)
	if (spec.collectNeedsUser || spec.holdsSecrets) && userID == "" {
		return empty, nil
	}
	collection := &localCollection{objects: map[string]localObject{}, report: &SyncReport{}, optIn: allKindOptIn(), userID: userID}
	if spec.holdsSecrets {
		optIn, err := s.engine.loadKindOptIn(ctx, userID)
		if err != nil {
			return CollectKindObjectsResult{}, err
		}
		if !optIn.enabled(spec.optIn) {
			return empty, nil
		}
		collection.secretState = CollectSecretWithheld
		if request.RevealSecrets {
			collection.secretState = s.collectSecretState()
		}
		collection.withheld, collection.revealed = map[string]withheldObject{}, map[string]bool{}
	}
	if err := spec.collect(s.engine, ctx, collection); err != nil {
		return CollectKindObjectsResult{}, err
	}
	result := make([]CollectKindObject, 0, len(collection.objects)+len(collection.withheld))
	for id, object := range collection.objects {
		result = append(result, CollectKindObject{
			ID: id, Kind: object.kind, Name: compareName(id, object.kind, object.plaintext),
			UpdatedAt: localRevision(object.kind, object.plaintext), Payload: string(object.plaintext),
		})
		if collection.revealed[id] {
			result[len(result)-1].SecretSet, result[len(result)-1].SecretState = true, CollectSecretRevealed
		}
	}
	for id, object := range collection.withheld {
		result = append(result, CollectKindObject{
			ID: id, Kind: spec.kind, Name: object.name, UpdatedAt: object.updatedAt, SecretSet: true, SecretState: object.state,
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	warnings := append([]string{}, collection.report.Warnings...)
	return CollectKindObjectsResult{Objects: result, Warnings: warnings}, nil
}
