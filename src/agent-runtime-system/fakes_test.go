package agentruntime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
	placeholdersystem "eucli-box/src/placeholder-system"
)

type runtimeFakes struct {
	storage      *fakeRuntimeStorage
	roles        *fakeRuntimeRoles
	provider     *fakeRuntimeProvider
	tool         *fakeRuntimeTools
	placeholders *fakeRuntimePlaceholders
}

func newRuntimeFakes() *runtimeFakes {
	return &runtimeFakes{storage: newFakeRuntimeStorage(), roles: &fakeRuntimeRoles{}, provider: &fakeRuntimeProvider{}, tool: newFakeRuntimeTools(), placeholders: &fakeRuntimePlaceholders{}}
}

type fakeRuntimeStorage struct {
	mu                   sync.Mutex
	sessions             map[string]types.Session
	workspaces           map[string]types.Workspace
	images               map[string]string
	hookLibrary          types.HookPromptLibrary
	compressionConfig    types.ContextCompressionConfig
	conversationImage    types.ConversationImageConfig
	toolAutoAsync        types.ToolAutoAsyncConfig
	toolAutoAsyncErr     error
	toolParallelLimit    types.ToolParallelLimitConfig
	toolParallelLimitSet bool
	toolParallelLimitErr error
	listScopesErr        error
	loadCount            int
	messageSaveCount     int
	saveMessagesErr      error
	onSaveMessages       func(types.SessionMessageSave)
}

func newFakeRuntimeStorage() *fakeRuntimeStorage {
	return &fakeRuntimeStorage{
		sessions:   map[string]types.Session{},
		workspaces: map[string]types.Workspace{},
		images:     map[string]string{},
		compressionConfig: types.ContextCompressionConfig{
			Coordinate:           types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"},
			RetainRecentMessages: types.DefaultContextCompressionRetainRecentMessages,
			UpdatedAt:            time.Now().UTC(),
		},
		conversationImage: types.DefaultConversationImageConfig(),
	}
}

func (f *fakeRuntimeStorage) LoadConversationImageConfig(ctx context.Context) (types.ConversationImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conversationImage, nil
}

func (f *fakeRuntimeStorage) SaveConversationImageConfig(ctx context.Context, config types.ConversationImageConfig) (types.ConversationImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conversationImage = types.NormalizeConversationImageConfig(config)
	return f.conversationImage, nil
}

func (f *fakeRuntimeStorage) LoadToolAutoAsyncConfig(ctx context.Context) (types.ToolAutoAsyncConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.toolAutoAsyncErr != nil {
		return types.ToolAutoAsyncConfig{}, f.toolAutoAsyncErr
	}
	if f.toolAutoAsync == (types.ToolAutoAsyncConfig{}) {
		return types.DefaultToolAutoAsyncConfig(), nil
	}
	return f.toolAutoAsync, nil
}

func (f *fakeRuntimeStorage) SaveToolAutoAsyncConfig(ctx context.Context, config types.ToolAutoAsyncConfig) (types.ToolAutoAsyncConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.toolAutoAsync = types.NormalizeToolAutoAsyncConfig(config)
	return f.toolAutoAsync, nil
}

func (f *fakeRuntimeStorage) LoadToolParallelLimitConfig(ctx context.Context) (types.ToolParallelLimitConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.toolParallelLimitErr != nil {
		return types.ToolParallelLimitConfig{}, f.toolParallelLimitErr
	}
	if !f.toolParallelLimitSet {
		return types.DefaultToolParallelLimitConfig(), nil
	}
	return f.toolParallelLimit, nil
}

func (f *fakeRuntimeStorage) SaveToolParallelLimitConfig(ctx context.Context, config types.ToolParallelLimitConfig) (types.ToolParallelLimitConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.toolParallelLimitSet = true
	f.toolParallelLimit = types.NormalizeToolParallelLimitConfig(config)
	f.toolParallelLimit.UpdatedAt = time.Now().UTC()
	return f.toolParallelLimit, nil
}

func (f *fakeRuntimeStorage) LoadContextCompressionConfig(ctx context.Context) (types.ContextCompressionConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.compressionConfig, nil
}

func (f *fakeRuntimeStorage) LoadHookPromptLibrary(ctx context.Context) (types.HookPromptLibrary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hookLibrary, nil
}

type fakeRuntimePlaceholders struct {
	library types.PlaceholderLibrary
}

func (f *fakeRuntimePlaceholders) ResolvePromptMessages(ctx context.Context, messages []types.PromptMessage) ([]types.PromptMessage, error) {
	out := make([]types.PromptMessage, len(messages))
	copy(out, messages)
	for index := range out {
		out[index].Content = placeholdersystem.Resolve(out[index].Content, f.library).Text
	}
	return out, nil
}

func (f *fakeRuntimeStorage) SaveSession(ctx context.Context, session types.Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[f.sessionKey(session)] = session
	return nil
}

func (f *fakeRuntimeStorage) SaveSessionMessages(ctx context.Context, save types.SessionMessageSave) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onSaveMessages != nil {
		f.onSaveMessages(save)
	}
	if f.saveMessagesErr != nil {
		return f.saveMessagesErr
	}
	f.messageSaveCount++
	session := save.Session
	key := f.sessionKey(session)
	merged, ok := f.sessions[key]
	if save.ExpectedVersion > 0 {
		if !ok || merged.Version != save.ExpectedVersion {
			return apperrors.New("fake-storage", "storage.conflict", "session version changed concurrently")
		}
	}
	if !ok {
		merged = session
		merged.Messages = nil
	}
	merged.Status = string(save.Status)
	merged.Metadata = fakeApplySessionMetadataPatch(merged.Metadata, save.MetadataPatch)
	merged.AsyncToolTasks = types.MergeAsyncToolTasks(merged.AsyncToolTasks, session.AsyncToolTasks)
	for _, condition := range save.Conditions {
		messageID := strings.TrimSpace(condition.MessageID)
		if messageID == "" && condition.Expected != nil {
			messageID = condition.Expected.ID
		}
		if err := fakeValidateMessageExpected(merged, messageID, condition.Expected); err != nil {
			return err
		}
	}
	for _, delete := range save.Deletes {
		messageID := strings.TrimSpace(delete.MessageID)
		if messageID == "" && delete.Expected != nil {
			messageID = delete.Expected.ID
		}
		if err := fakeValidateMessageExpected(merged, messageID, delete.Expected); err != nil {
			return err
		}
	}
	validated := merged
	for _, delete := range save.Deletes {
		validated = fakeRemoveSessionMessage(validated, delete.MessageID)
	}
	for _, write := range save.Writes {
		if err := fakeValidateMessageExpected(validated, write.Message.ID, write.Expected); err != nil {
			return err
		}
		if fakeShouldValidateMessageBranchSlot(validated, write.Message) {
			if err := fakeValidateMessageBranchSlotAvailable(validated, write.Message); err != nil {
				return err
			}
		}
		validated = fakeUpsertSessionMessage(validated, write.Message)
	}
	merged = validated
	merged.Version++
	f.sessions[key] = merged
	return nil
}

func (f *fakeRuntimeStorage) ClaimAsyncToolResult(ctx context.Context, session types.Session, taskID string, runID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := f.sessionKey(session)
	stored, ok := f.sessions[key]
	if !ok {
		return false, nil
	}
	taskID = strings.TrimSpace(taskID)
	for index := range stored.AsyncToolTasks {
		if strings.TrimSpace(stored.AsyncToolTasks[index].ID) != taskID {
			continue
		}
		if !stored.AsyncToolTasks[index].CompletedAt.IsZero() || !stored.AsyncToolTasks[index].InjectionClaimedAt.IsZero() {
			return false, nil
		}
		stored.AsyncToolTasks[index].InjectionClaimedAt = time.Now().UTC()
		stored.AsyncToolTasks[index].InjectionClaimRunID = strings.TrimSpace(runID)
		f.sessions[key] = stored
		return true, nil
	}
	for _, task := range session.AsyncToolTasks {
		if strings.TrimSpace(task.ID) != taskID {
			continue
		}
		task.InjectionClaimedAt = time.Now().UTC()
		task.InjectionClaimRunID = strings.TrimSpace(runID)
		stored.AsyncToolTasks = append(stored.AsyncToolTasks, task)
		f.sessions[key] = stored
		return true, nil
	}
	return false, nil
}

func (f *fakeRuntimeStorage) ReleaseAsyncToolResultClaim(ctx context.Context, session types.Session, taskID string, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := f.sessionKey(session)
	stored, ok := f.sessions[key]
	if !ok {
		return nil
	}
	taskID = strings.TrimSpace(taskID)
	for index := range stored.AsyncToolTasks {
		if strings.TrimSpace(stored.AsyncToolTasks[index].ID) != taskID {
			continue
		}
		if !stored.AsyncToolTasks[index].CompletedAt.IsZero() || stored.AsyncToolTasks[index].InjectionClaimedAt.IsZero() {
			return nil
		}
		if owner := strings.TrimSpace(stored.AsyncToolTasks[index].InjectionClaimRunID); owner != "" && owner != strings.TrimSpace(runID) {
			return nil
		}
		stored.AsyncToolTasks[index].InjectionClaimedAt = time.Time{}
		stored.AsyncToolTasks[index].InjectionClaimRunID = ""
		f.sessions[key] = stored
		return nil
	}
	return nil
}

func fakeApplySessionMetadataPatch(current map[string]string, patch map[string]string) map[string]string {
	if len(patch) == 0 {
		return current
	}
	out := make(map[string]string, len(current)+len(patch))
	for key, value := range current {
		key = strings.TrimSpace(key)
		if key != "" {
			out[key] = value
		}
	}
	for key, value := range patch {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			delete(out, key)
			continue
		}
		out[key] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func fakeValidateMessageExpected(session types.Session, messageID string, expected *types.Message) error {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return errors.New("message id is required")
	}
	current, ok := messageByID(session.Messages, messageID)
	if expected == nil {
		if ok {
			return apperrors.New("fake-storage", "storage.conflict", "message already exists")
		}
		return nil
	}
	if !ok || !fakeMessageMatchesExpected(current, *expected) {
		return apperrors.New("fake-storage", "storage.conflict", "message was changed or deleted")
	}
	return nil
}

func fakeMessageMatchesExpected(current types.Message, expected types.Message) bool {
	return current.ID == expected.ID && current.Type == expected.Type && strings.TrimSpace(current.ParentMessageID) == strings.TrimSpace(expected.ParentMessageID) && fakeNormalizeBranchID(current.BranchID) == fakeNormalizeBranchID(expected.BranchID) && current.UpdatedAt.Equal(expected.UpdatedAt)
}

func fakeShouldValidateMessageBranchSlot(session types.Session, message types.Message) bool {
	current, ok := messageByID(session.Messages, message.ID)
	if !ok {
		return true
	}
	return !fakeSameMessageBranchSlot(current, message)
}

func fakeValidateMessageBranchSlotAvailable(session types.Session, message types.Message) error {
	messageID := strings.TrimSpace(message.ID)
	if messageID == "" {
		return errors.New("message id is required")
	}
	for _, current := range session.Messages {
		if strings.TrimSpace(current.ID) == messageID {
			continue
		}
		if fakeSameMessageBranchSlot(current, message) {
			return apperrors.New("fake-storage", "storage.conflict", "message branch slot is already occupied")
		}
	}
	return nil
}

func fakeSameMessageBranchSlot(left types.Message, right types.Message) bool {
	return strings.TrimSpace(left.ParentMessageID) == strings.TrimSpace(right.ParentMessageID) && fakeNormalizeBranchID(left.BranchID) == fakeNormalizeBranchID(right.BranchID)
}

func fakeNormalizeBranchID(branchID string) string {
	branchID = strings.TrimSpace(branchID)
	if branchID == "" {
		return defaultRuntimeBranchID
	}
	return branchID
}

func fakeRemoveSessionMessage(session types.Session, messageID string) types.Session {
	messageID = strings.TrimSpace(messageID)
	next := make([]types.Message, 0, len(session.Messages))
	for _, message := range session.Messages {
		if message.ID == messageID {
			continue
		}
		next = append(next, message)
	}
	session.Messages = next
	return session
}

func fakeUpsertSessionMessage(session types.Session, message types.Message) types.Session {
	for index := range session.Messages {
		if session.Messages[index].ID != message.ID {
			continue
		}
		session.Messages[index] = message
		return session
	}
	session.Messages = append(session.Messages, message)
	return session
}

func (f *fakeRuntimeStorage) LoadSession(ctx context.Context, roleID string, sessionID string) (types.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadCount++
	session, ok := f.sessions[roleID+"/"+sessionID]
	if !ok {
		return types.Session{}, errors.New("session missing")
	}
	return cloneFakeRuntimeSession(session), nil
}

func (f *fakeRuntimeStorage) LoadWorkspaceSession(ctx context.Context, workspaceID string, roleID string, sessionID string) (types.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadCount++
	session, ok := f.sessions["workspaces/"+workspaceID+"/"+roleID+"/"+sessionID]
	if !ok {
		return types.Session{}, errors.New("workspace session missing")
	}
	return cloneFakeRuntimeSession(session), nil
}

func cloneFakeRuntimeSession(session types.Session) types.Session {
	messages := session.Messages
	session.Messages = make([]types.Message, len(messages))
	for index, message := range messages {
		session.Messages[index] = cloneRunMessageSnapshot(message)
	}
	session.AsyncToolTasks = append([]types.AsyncToolTask(nil), session.AsyncToolTasks...)
	return session
}

func (f *fakeRuntimeStorage) ListSessionScopes(ctx context.Context) ([]types.SessionScope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listScopesErr != nil {
		return nil, f.listScopesErr
	}
	seen := map[string]types.SessionScope{}
	for _, session := range f.sessions {
		roleID := strings.TrimSpace(session.RoleID)
		workspaceID := strings.TrimSpace(session.WorkspaceID)
		if roleID == "" {
			continue
		}
		key := workspaceID + "\x00" + roleID
		seen[key] = types.SessionScope{RoleID: roleID, WorkspaceID: workspaceID}
	}
	out := make([]types.SessionScope, 0, len(seen))
	for _, scope := range seen {
		out = append(out, scope)
	}
	return out, nil
}

func (f *fakeRuntimeStorage) ListSessions(ctx context.Context, roleID string) ([]types.SessionSummary, error) {
	return f.listSessionSummaries(func(session types.Session) bool {
		return strings.TrimSpace(session.WorkspaceID) == "" && strings.TrimSpace(session.RoleID) == strings.TrimSpace(roleID)
	}), nil
}

func (f *fakeRuntimeStorage) ListWorkspaceSessions(ctx context.Context, workspaceID string, roleID string) ([]types.SessionSummary, error) {
	return f.listSessionSummaries(func(session types.Session) bool {
		return strings.TrimSpace(session.WorkspaceID) == strings.TrimSpace(workspaceID) && strings.TrimSpace(session.RoleID) == strings.TrimSpace(roleID)
	}), nil
}

func (f *fakeRuntimeStorage) listSessionSummaries(match func(types.Session) bool) []types.SessionSummary {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []types.SessionSummary{}
	for _, session := range f.sessions {
		if !match(session) {
			continue
		}
		out = append(out, types.SessionSummary{
			ID:            session.ID,
			RoleID:        session.RoleID,
			WorkspaceID:   session.WorkspaceID,
			Title:         session.Title,
			Status:        session.Status,
			Version:       session.Version,
			UpdatedAt:     session.UpdatedAt,
			LastActive:    session.LastActive,
			NeedsRecovery: types.SessionNeedsStartupRecovery(session),
		})
	}
	return out
}

func (f *fakeRuntimeStorage) sessionKey(session types.Session) string {
	if strings.TrimSpace(session.WorkspaceID) != "" {
		return "workspaces/" + session.WorkspaceID + "/" + session.RoleID + "/" + session.ID
	}
	return session.RoleID + "/" + session.ID
}

// lastSession 返回已落盘会话的一份深拷贝快照。
// 存储里的会话会被运行协程持续改写（含 Messages 底层数组），
// 只做浅拷贝会把同一片内存交到测试协程手里，与写入方构成数据竞争——
// 这正是 -race 能抓到的写-读冲突。快照式读取让「读已落盘的事实」不再与写入共享内存。
func (f *fakeRuntimeStorage) lastSession() types.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, session := range f.sessions {
		return cloneFakeSession(session)
	}
	return types.Session{}
}

// cloneFakeSession 复制会话的消息、任务与附件切片，切断与存储副本的共享底层数组。
func cloneFakeSession(session types.Session) types.Session {
	session.Messages = cloneRunMessages(session.Messages)
	if len(session.AsyncToolTasks) > 0 {
		session.AsyncToolTasks = append([]types.AsyncToolTask(nil), session.AsyncToolTasks...)
	}
	return session
}

func cloneRunMessages(messages []types.Message) []types.Message {
	if len(messages) == 0 {
		return nil
	}
	out := make([]types.Message, len(messages))
	for index, message := range messages {
		out[index] = cloneRunMessageSnapshot(message)
	}
	return out
}

func (f *fakeRuntimeStorage) updateMessageContent(t *testing.T, roleID string, sessionID string, messageID string, content string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	key := roleID + "/" + sessionID
	session, ok := f.sessions[key]
	if !ok {
		t.Fatalf("session %s was not found", key)
	}
	for index := range session.Messages {
		if session.Messages[index].ID != messageID {
			continue
		}
		updatedAt := session.Messages[index].UpdatedAt.Add(time.Second)
		if !updatedAt.After(session.Messages[index].UpdatedAt) {
			updatedAt = time.Now().UTC()
		}
		session.Messages[index].Content = content
		session.Messages[index].UpdatedAt = updatedAt
		f.sessions[key] = session
		return
	}
	t.Fatalf("message %s was not found in %#v", messageID, session.Messages)
}

func (f *fakeRuntimeStorage) SaveSessionMessageAttachment(ctx context.Context, roleID string, sessionID string, attachment types.RunAttachment) (types.MessageAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if attachment.Kind != "image" {
		return types.MessageAttachment{}, errors.New("unsupported attachment kind")
	}
	path := "sessions/roles/" + roleID + "/" + sessionID + "/attachments/att-image/image.png"
	f.images[path] = attachment.DataURL
	return types.MessageAttachment{ID: "att-image", Kind: "image", Name: attachment.Name, Mime: "image/png", Path: path}, nil
}

func (f *fakeRuntimeStorage) SaveWorkspaceSessionMessageAttachment(ctx context.Context, workspaceID string, roleID string, sessionID string, attachment types.RunAttachment) (types.MessageAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if attachment.Kind != "image" {
		return types.MessageAttachment{}, errors.New("unsupported attachment kind")
	}
	path := "sessions/workspaces/" + workspaceID + "/" + roleID + "/" + sessionID + "/attachments/att-image/image.png"
	f.images[path] = attachment.DataURL
	return types.MessageAttachment{ID: "att-image", Kind: "image", Name: attachment.Name, Mime: "image/png", Path: path}, nil
}

func (f *fakeRuntimeStorage) LoadWorkspace(ctx context.Context, workspaceID string) (types.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	workspace, ok := f.workspaces[workspaceID]
	if !ok {
		return types.Workspace{}, errors.New("workspace missing")
	}
	return workspace, nil
}

func (f *fakeRuntimeStorage) LoadSessionAttachmentPreviewImage(ctx context.Context, relPath string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dataURL := f.images[relPath]
	if dataURL == "" {
		return "", errors.New("preview image missing")
	}
	return dataURL, nil
}

func (f *fakeRuntimeStorage) LoadSessionAttachmentImage(ctx context.Context, relPath string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dataURL := f.images[relPath]
	if dataURL == "" {
		return "", errors.New("image missing")
	}
	return dataURL, nil
}

type fakeRuntimeRoles struct {
	policy             types.ToolPolicy
	hookPromptPresetID string
}

func (f *fakeRuntimeRoles) BuildContext(ctx context.Context, roleID string, session types.Session, tools []types.ToolDefinition) (types.RoleContext, error) {
	policy := f.currentPolicy()
	return types.RoleContext{RoleID: roleID, RoleName: "Developer", ModelConfig: types.ModelConfig{Candidates: []types.RoleModelCandidate{{ID: "cand-primary", Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}}}, DefaultCandidateID: "cand-primary", Temperature: 0.7}, Messages: session.Messages, Tools: tools, NativeTools: fakeRuntimeNativeTools(tools, policy.NativeTools), ToolPolicy: policy, HookPromptPresetID: f.hookPromptPresetID}, nil
}

func (f *fakeRuntimeRoles) GetToolPolicy(ctx context.Context, roleID string) (types.ToolPolicy, error) {
	return f.currentPolicy(), nil
}

func (f *fakeRuntimeRoles) currentPolicy() types.ToolPolicy {
	if len(f.policy.Tools) > 0 || len(f.policy.NativeTools) > 0 || len(f.policy.RunModes) > 0 {
		return f.policy
	}
	return types.ToolPolicy{Tools: []string{"file-reader"}, RunModes: map[string]types.ToolRunMode{"file-reader": types.ToolRunAsk}}
}

func fakeRuntimeNativeTools(tools []types.ToolDefinition, names []string) []types.ToolDefinition {
	if len(tools) == 0 || len(names) == 0 {
		return nil
	}
	byName := map[string]types.ToolDefinition{}
	for _, tool := range tools {
		if tool.ID != "" {
			byName[tool.ID] = tool
		}
		if tool.Name != "" {
			byName[tool.Name] = tool
		}
	}
	nativeTools := make([]types.ToolDefinition, 0, len(names))
	for _, name := range names {
		if tool, ok := byName[name]; ok {
			nativeTools = append(nativeTools, tool)
		}
	}
	return nativeTools
}

type fakeRuntimeProvider struct {
	mu                    sync.Mutex
	responses             []types.ModelResponse
	errors                []error
	streamEvents          []types.ModelStreamEvent
	streamEventsBatches   [][]types.ModelStreamEvent
	streamResponse        types.ModelResponse
	streamResponses       []types.ModelResponse
	streamErrors          []error
	streamPostErrors      []error
	callBlocks            []chan struct{}
	alwaysTool            bool
	completeDelay         time.Duration
	streamEventGap        time.Duration
	streamFirstEventDelay time.Duration
	calls                 int
	requests              []types.ModelRequest
	block                 chan struct{}
	err                   error
	panicValue            any
}

func (f *fakeRuntimeProvider) Complete(ctx context.Context, request types.ModelRequest) (types.ModelResponse, error) {
	if f.panicValue != nil {
		panic(f.panicValue)
	}
	if f.completeDelay > 0 {
		select {
		case <-time.After(f.completeDelay):
		case <-ctx.Done():
			return types.ModelResponse{}, ctx.Err()
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return types.ModelResponse{}, ctx.Err()
		}
	}
	f.mu.Lock()
	f.calls++
	f.requests = append(f.requests, request)
	callBlock := f.nextCallBlockLocked()
	f.mu.Unlock()
	if callBlock != nil {
		select {
		case <-callBlock:
		case <-ctx.Done():
			return types.ModelResponse{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return types.ModelResponse{}, f.err
	}
	if len(f.errors) > 0 {
		err := f.errors[0]
		f.errors = f.errors[1:]
		if err != nil {
			return types.ModelResponse{}, err
		}
	}
	if f.alwaysTool {
		return types.ModelResponse{ID: "m", Content: "tool", ToolIntents: []types.ToolIntent{{ID: "intent-1", ToolName: "file-reader"}}}, nil
	}
	if len(f.responses) == 0 {
		return types.ModelResponse{ID: "default", Content: "done"}, nil
	}
	response := f.responses[0]
	f.responses = f.responses[1:]
	return response, nil
}

func (f *fakeRuntimeProvider) CompleteStream(ctx context.Context, request types.ModelRequest, onEvent types.ModelStreamHandler) (types.ModelResponse, error) {
	if f.panicValue != nil {
		panic(f.panicValue)
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return types.ModelResponse{}, ctx.Err()
		}
	}
	f.mu.Lock()
	f.calls++
	f.requests = append(f.requests, request)
	callBlock := f.nextCallBlockLocked()
	f.mu.Unlock()
	if callBlock != nil {
		select {
		case <-callBlock:
		case <-ctx.Done():
			return types.ModelResponse{}, ctx.Err()
		}
	}
	f.mu.Lock()
	if f.err != nil {
		f.mu.Unlock()
		return types.ModelResponse{}, f.err
	}
	if len(f.streamErrors) > 0 {
		err := f.streamErrors[0]
		f.streamErrors = f.streamErrors[1:]
		if err != nil {
			f.mu.Unlock()
			return types.ModelResponse{}, err
		}
	}
	events := append([]types.ModelStreamEvent(nil), f.streamEvents...)
	if len(f.streamEventsBatches) > 0 {
		events = append([]types.ModelStreamEvent(nil), f.streamEventsBatches[0]...)
		f.streamEventsBatches = f.streamEventsBatches[1:]
	}
	var postErr error
	if len(f.streamPostErrors) > 0 {
		postErr = f.streamPostErrors[0]
		f.streamPostErrors = f.streamPostErrors[1:]
	}
	eventGap := f.streamEventGap
	firstEventDelay := f.streamFirstEventDelay
	response := f.streamResponse
	if len(f.streamResponses) > 0 {
		response = f.streamResponses[0]
		f.streamResponses = f.streamResponses[1:]
	}
	if response.ID == "" && response.Content == "" && len(response.ToolIntents) == 0 {
		response = types.ModelResponse{ID: "default-stream", Content: "done"}
	}
	f.mu.Unlock()
	if len(events) > 0 && firstEventDelay > 0 {
		select {
		case <-time.After(firstEventDelay):
		case <-ctx.Done():
			return types.ModelResponse{}, ctx.Err()
		}
	}
	for index, event := range events {
		if index > 0 && eventGap > 0 {
			select {
			case <-time.After(eventGap):
			case <-ctx.Done():
				return types.ModelResponse{}, ctx.Err()
			}
		}
		if onEvent != nil {
			if err := onEvent(event); err != nil {
				return types.ModelResponse{}, err
			}
		}
	}
	if postErr != nil {
		return types.ModelResponse{}, postErr
	}
	return response, nil
}

func (f *fakeRuntimeProvider) nextCallBlockLocked() chan struct{} {
	if len(f.callBlocks) == 0 {
		return nil
	}
	block := f.callBlocks[0]
	f.callBlocks = f.callBlocks[1:]
	return block
}

func (f *fakeRuntimeProvider) lastPromptMessageIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return nil
	}
	request := f.requests[len(f.requests)-1]
	ids := make([]string, 0, len(request.Messages))
	for _, message := range request.Messages {
		ids = append(ids, message.ID)
	}
	return ids
}

func (f *fakeRuntimeProvider) lastRequest() types.ModelRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return types.ModelRequest{}
	}
	return f.requests[len(f.requests)-1]
}

func (f *fakeRuntimeProvider) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func waitProviderCallCount(t *testing.T, provider *fakeRuntimeProvider, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if provider.callCount() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("provider call count did not reach %d, got %d", want, provider.callCount())
}

type fakeRuntimeTools struct {
	mu                  sync.Mutex
	prepareDecision     types.PermissionDecision
	prepareDecisions    map[string]types.PermissionDecision
	prepareErr          error
	confirmedDecision   types.PermissionDecision
	executeCount        int
	activeExecutions    int
	maxActiveExecutions int
	executeDelay        time.Duration
	executeDelays       map[string]time.Duration
	executeBlock        <-chan struct{}
	executeBlocks       map[string]<-chan struct{}
	executeResult       types.ToolResult
	executeResults      map[string]types.ToolResult
	executeCancelResult types.ToolResult
	executeErr          error
	outputUpdates       []types.ToolOutputUpdate
	outputUpdatesByCall map[string][]types.ToolOutputUpdate
	toolSummaries       []types.ToolSummary
	loadToolErrors      map[string]error
	loadedToolIDs       []string
	normalizedIntents   []types.ToolIntent
}

func newFakeRuntimeTools() *fakeRuntimeTools {
	return &fakeRuntimeTools{prepareDecision: types.PermissionDecision{ID: "decision-1", Status: types.PermissionStatusAllowed}}
}

func (f *fakeRuntimeTools) NormalizeIntent(ctx context.Context, intent types.ToolIntent) (types.ToolAction, error) {
	f.normalizedIntents = append(f.normalizedIntents, intent)
	return types.ToolAction{ID: intent.ID, ToolName: intent.ToolName, Arguments: intent.Arguments, InvocationMode: intent.InvocationMode, Raw: intent.Raw}, nil
}

func (f *fakeRuntimeTools) Prepare(ctx context.Context, scope types.ToolRunScope, action types.ToolAction) (types.ToolRunPlan, error) {
	if f.prepareErr != nil {
		return types.ToolRunPlan{}, f.prepareErr
	}
	decision := f.prepareDecision
	if f.prepareDecisions != nil {
		if configured, ok := f.prepareDecisions[action.ID]; ok {
			decision = configured
		}
	}
	if decision.ID == "" {
		decision.ID = "decision-" + action.ID
	}
	decision.ActionID = action.ID
	decision.ToolName = action.ToolName
	planStatus := types.ToolPlanStatusReady
	switch decision.Status {
	case types.PermissionStatusDenied:
		planStatus = types.ToolPlanStatusDenied
	case types.PermissionStatusNeedsConfirmation:
		planStatus = types.ToolPlanStatusNeedsConfirmation
	}
	return types.ToolRunPlan{ID: "plan-1", RoleID: scope.RoleID, Scope: scope, Action: action, Tool: types.ToolDefinition{ID: action.ToolName, Name: action.ToolName, Description: "tool", Type: "local"}, InvocationMode: action.InvocationMode, Decision: decision, PlanStatus: planStatus}, nil
}

func (f *fakeRuntimeTools) ApplyConfirmation(ctx context.Context, plan types.ToolRunPlan, confirmation types.ToolConfirmation) (types.ToolRunPlan, error) {
	decision := f.confirmedDecision
	if decision.ID == "" {
		decision = types.PermissionDecision{ID: plan.Decision.ID, ActionID: plan.Action.ID, ToolName: plan.Action.ToolName, Status: types.PermissionStatusAllowed}
	}
	plan.Decision = decision
	switch decision.Status {
	case types.PermissionStatusDenied:
		plan.PlanStatus = types.ToolPlanStatusDenied
	default:
		plan.PlanStatus = types.ToolPlanStatusReady
	}
	return plan, nil
}

func (f *fakeRuntimeTools) Execute(ctx context.Context, plan types.ToolRunPlan) (types.ToolResult, error) {
	return f.executeWith(ctx, plan, nil)
}

func (f *fakeRuntimeTools) ExecuteWithOutputUpdate(ctx context.Context, plan types.ToolRunPlan, onUpdate func(update types.ToolOutputUpdate)) (types.ToolResult, error) {
	return f.executeWith(ctx, plan, onUpdate)
}

func (f *fakeRuntimeTools) executeWith(ctx context.Context, plan types.ToolRunPlan, onUpdate func(update types.ToolOutputUpdate)) (types.ToolResult, error) {
	f.mu.Lock()
	f.executeCount++
	updates := f.outputUpdatesForLocked(plan)
	if onUpdate != nil && len(updates) > 0 {
		f.mu.Unlock()
		for _, update := range updates {
			onUpdate(update)
		}
		return f.finishExecute(ctx, plan)
	}
	f.mu.Unlock()
	return f.finishExecute(ctx, plan)
}

// outputUpdatesForLocked 返回这次调用要推送的实时输出：按调用配置优先，其次全局。
func (f *fakeRuntimeTools) outputUpdatesForLocked(plan types.ToolRunPlan) []types.ToolOutputUpdate {
	if configured, ok := f.outputUpdatesByCall[plan.Action.ID]; ok {
		return append([]types.ToolOutputUpdate(nil), configured...)
	}
	return append([]types.ToolOutputUpdate(nil), f.outputUpdates...)
}

// executeBlockForLocked 返回这次调用要等的放行信号：按调用配置优先，其次全局。
func (f *fakeRuntimeTools) executeBlockForLocked(plan types.ToolRunPlan) <-chan struct{} {
	if configured, ok := f.executeBlocks[plan.Action.ID]; ok {
		return configured
	}
	return f.executeBlock
}

func (f *fakeRuntimeTools) finishExecute(ctx context.Context, plan types.ToolRunPlan) (types.ToolResult, error) {
	f.mu.Lock()
	f.activeExecutions++
	if f.activeExecutions > f.maxActiveExecutions {
		f.maxActiveExecutions = f.activeExecutions
	}
	delay := f.executeDelay
	if f.executeDelays != nil {
		if configured, ok := f.executeDelays[plan.Action.ID]; ok {
			delay = configured
		}
	}
	block := f.executeBlockForLocked(plan)
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			f.mu.Lock()
			f.activeExecutions--
			result := f.executeCancelResult
			f.mu.Unlock()
			if result.ID != "" {
				result.ActionID = plan.Action.ID
				result.ToolName = plan.Action.ToolName
				return result, nil
			}
			return types.ToolResult{}, ctx.Err()
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			f.mu.Lock()
			f.activeExecutions--
			result := f.executeCancelResult
			f.mu.Unlock()
			if result.ID != "" {
				result.ActionID = plan.Action.ID
				result.ToolName = plan.Action.ToolName
				return result, nil
			}
			return types.ToolResult{}, ctx.Err()
		}
	}
	f.mu.Lock()
	f.activeExecutions--
	configured, hasConfigured := f.executeResults[plan.Action.ID]
	result := f.executeResult
	f.mu.Unlock()
	if hasConfigured {
		configured.ActionID = plan.Action.ID
		configured.ToolName = plan.Action.ToolName
		return configured, nil
	}
	if result.ID != "" {
		result.ActionID = plan.Action.ID
		result.ToolName = plan.Action.ToolName
		return result, nil
	}
	if f.executeErr != nil {
		return types.ToolResult{}, f.executeErr
	}
	return types.ToolResult{ID: "result-1", ActionID: plan.Action.ID, ToolName: plan.Action.ToolName, Status: types.ToolStatusSuccess, Content: "tool ok", CreatedAt: time.Now().UTC()}, nil
}

func (f *fakeRuntimeTools) waitExecuteIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		active := f.activeExecutions
		f.mu.Unlock()
		if active == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	active := f.activeExecutions
	f.mu.Unlock()
	t.Fatalf("tool executions did not become idle, active=%d", active)
}

func (f *fakeRuntimeTools) waitExecuteCount(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.executeCountSnapshot() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("execute count did not reach %d, got %d", want, f.executeCountSnapshot())
}

func (f *fakeRuntimeTools) executeCountSnapshot() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.executeCount
}

// activeExecutionCount 返回此刻仍在执行的工具数量；与 waitExecuteIdle 同源。
func (f *fakeRuntimeTools) activeExecutionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.activeExecutions
}

func (f *fakeRuntimeTools) loadedToolIDSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.loadedToolIDs...)
}

func (f *fakeRuntimeTools) LoadTool(ctx context.Context, toolID string) (types.ToolDefinition, error) {
	f.mu.Lock()
	f.loadedToolIDs = append(f.loadedToolIDs, toolID)
	f.mu.Unlock()
	if err, ok := f.loadToolErrors[toolID]; ok {
		return types.ToolDefinition{}, err
	}
	for _, summary := range f.listToolSummaries() {
		if summary.ID == toolID {
			return types.ToolDefinition{ID: summary.ID, Name: summary.Name, Description: summary.Description, Type: summary.Type}, nil
		}
	}
	return types.ToolDefinition{ID: toolID, Name: toolID, Description: "tool", Type: "local"}, nil
}

func (f *fakeRuntimeTools) ListTools(ctx context.Context) ([]types.ToolSummary, error) {
	return f.listToolSummaries(), nil
}

func (f *fakeRuntimeTools) listToolSummaries() []types.ToolSummary {
	if len(f.toolSummaries) > 0 {
		return append([]types.ToolSummary(nil), f.toolSummaries...)
	}
	return []types.ToolSummary{{ID: "file-reader", Name: "file-reader", Description: "Read files", Type: "local"}}
}
