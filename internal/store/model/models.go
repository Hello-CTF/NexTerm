package model

var AllModels = []any{
	AssetGroupRow{}, AssetRow{}, CredentialRow{}, Setting{}, AuditRow{}, ConversationRow{}, MessageRow{}, SnippetRow{}, KnownHostRow{}, RecordingRow{}, OutcomeRecord{}, CronJob{}, RunRow{}, RunEventRow{}, HitlRunRow{}, CheckpointRow{},
	TranscriptRow{}, TranscriptChunkRow{}, TranscriptChunkTS{}, TranscriptTSIndex{}, TranscriptKeyframe{}, CredentialTombstone{}, SyncTombstone{}, SyncState{}, MemoryEntry{}, MemorySettings{},
	AgentWatchRow{}, AgentWatchOutboxRow{}, AgentWatchTargetRow{},
	AppUser{}, UserDEK{}, UserDevice{}, UserSession{}, SyncCredential{}, UserSetting{}, DeviceEnrollCode{}, UserSyncObject{}, UserSyncHead{}, DeviceAgent{}, DeviceMetrics{}, DeviceMetricsHourly{}, UserTOTP{}, UserTOTPRecoveryCode{},
	UserE2EE{}, UserE2EELog{}, UserE2EEManifest{}, UserE2EEObject{}, UserE2EERequest{}, UserE2EEWorkspace{}, UserE2EEWorkspaceItem{},
	SharePreviewLink{}, ShareTranscriptLink{}, HostShare{}, CommandLog{}, ForwardRuleRow{}, ExecBatchRow{}, ExecBatchResultRow{}, ExecTargetSetRow{}, ExecTargetSetItemRow{},
	AgentOutcomeRow{}, AgentEvidenceKeyRow{}, AgentEvidenceAnchorRow{},
	StateRuleRow{},
	ConnectionTrust{},
	DeviceAlertSettings{}, DeviceAlertState{}, DeviceAlertEvent{}, AlertEvaluatorState{},
	P2PSigningKey{}, DeviceP2PKey{},
	MCPToken{},
}
