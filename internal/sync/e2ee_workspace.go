package sync

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The commands exist for the interface and are not built yet.
func errWorkspaceNotBuilt() error {
	return ipc.NewError(ipc.CodeUnsupported, msg.T("This version of NexTerm cannot do this yet"))
}

func (s *Service) E2EEWorkspaceStatus(_ context.Context) (E2EEWorkspaceStatus, error) {
	return E2EEWorkspaceStatus{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceInventory(_ context.Context) (E2EEWorkspaceInventory, error) {
	return E2EEWorkspaceInventory{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceItems(_ context.Context, _ E2EEWorkspaceItemsRequest) (E2EEWorkspaceItemsResult, error) {
	return E2EEWorkspaceItemsResult{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceTransfer(_ context.Context, _ E2EEWorkspaceTransferRequest) (E2EEWorkspaceTransferResult, error) {
	return E2EEWorkspaceTransferResult{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceExport(_ context.Context, _ E2EEWorkspaceExportRequest) (E2EEWorkspaceExportResult, error) {
	return E2EEWorkspaceExportResult{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceGiveUp(_ context.Context, _ E2EEWorkspaceGiveUpRequest) (E2EEWorkspaceGiveUpResult, error) {
	return E2EEWorkspaceGiveUpResult{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceDelete(_ context.Context, _ E2EEWorkspaceDeleteRequest) (E2EEWorkspaceStatus, error) {
	return E2EEWorkspaceStatus{}, errWorkspaceNotBuilt()
}

func (s *Service) E2EEWorkspaceStop(_ context.Context) (E2EEWorkspaceStatus, error) {
	return E2EEWorkspaceStatus{}, errWorkspaceNotBuilt()
}
