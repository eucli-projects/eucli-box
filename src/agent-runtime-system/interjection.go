package agentruntime

import (
	"context"
	"encoding/base64"
	"regexp"
	"sort"
	"strings"
	"time"

	"eucli-box/pkg/types"
	"eucli-box/pkg/utils"
)

var interjectionImageDataURLPattern = regexp.MustCompile(`^data:(image/(png|jpeg|jpg|webp|gif));base64,([A-Za-z0-9+/=\r\n]+)$`)

type queuedInterjection struct {
	id          string
	message     string
	attachments []types.RunAttachment
	createdAt   time.Time
}

// EnqueueRunInterjection 向一条活动中的普通对话运行排入插话。
// 校验与状态检查同受 s.mu 保护，确保与安全点消费、终态收口严格串行化。
func (s *system) EnqueueRunInterjection(ctx context.Context, runID string, request types.RunInterjectionRequest) (types.RunInterjectionMutationResult, error) {
	if err := ctx.Err(); err != nil {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("enqueue interjection context is cancelled", err)
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("run id is required", nil)
	}
	normalized, err := normalizeAndValidateInterjectionRequest(request)
	if err != nil {
		return types.RunInterjectionMutationResult{}, err
	}

	now := nowUTC()
	s.mu.Lock()
	record, err := s.lookupInterjectionTargetLocked(runID)
	if err != nil {
		s.mu.Unlock()
		return types.RunInterjectionMutationResult{}, err
	}
	res, source, update := enqueueIntoRecordLocked(record, normalized, now)
	s.mu.Unlock()

	s.publish(source, types.RunEventTypeInterjectionQueueUpdated, update)
	return res, nil
}

// enqueueIntoRecordLocked 在持有 s.mu 时把已规范化的插话原子压入活动运行的队列，
// 供显式 EnqueueRunInterjection 与 StartRun 自动汇入共用同一套原子状态变更。
func enqueueIntoRecordLocked(record *runRecord, normalized types.RunInterjectionRequest, now time.Time) (types.RunInterjectionMutationResult, eventSource, types.RunInterjectionQueueUpdate) {
	entry := queuedInterjection{
		id:          utils.NewID("interjection"),
		message:     normalized.Message,
		attachments: normalized.Attachments,
		createdAt:   now,
	}
	record.interjections = append(record.interjections, entry)
	record.interjectionRevision++
	itemView := interjectionItemView(entry)
	items := snapshotInterjectionItemsLocked(record)
	revision := record.interjectionRevision
	sessionID := record.state.SessionID
	source := eventSourceFromRecord(record)
	update := buildInterjectionQueueUpdateLocked(record, types.RunInterjectionActionEnqueued, items, nil, "", now)
	return types.RunInterjectionMutationResult{
		RunID:     record.runID,
		SessionID: sessionID,
		Item:      &itemView,
		Revision:  revision,
		Items:     items,
		UpdatedAt: now,
	}, source, update
}

// tryInterjectStartRunLocked 在 StartRun 持锁裁决期间判定本次消息请求是否应原子汇入既有活动运行。
// 规则：
//   - 仅作用于普通消息追加（RunOriginMessage、非 /compact、已指定 sessionID）；
//   - 若调用方未指定 parentMessageId（如子代理、主线续发、外部接口），命中同会话当前活动运行即自动插话；
//   - 若调用方指定了 parentMessageId，仅当该节点位于某活动运行的前沿（输入/最新/自有消息或起跑中同锚点）才自动插话；
//     指定历史祖先节点或其它空闲分支节点时返回 handled=false，保留显式平行分叉语义。
func (s *system) tryInterjectStartRunLocked(request types.RunRequest, now time.Time) (types.RunState, eventSource, types.RunInterjectionQueueUpdate, bool, error) {
	target, ok := s.findActiveInterjectionTargetLocked(request)
	if !ok {
		return types.RunState{}, eventSource{}, types.RunInterjectionQueueUpdate{}, false, nil
	}
	if target.isCompactRun || strings.TrimSpace(target.commandName) != "" {
		return types.RunState{}, eventSource{}, types.RunInterjectionQueueUpdate{}, true, runtimeInterjectionUnsupported("current run does not accept interjections", nil)
	}
	normalized, err := normalizeAndValidateInterjectionRequest(types.RunInterjectionRequest{
		Message:     request.Message,
		Attachments: request.Attachments,
	})
	if err != nil {
		return types.RunState{}, eventSource{}, types.RunInterjectionQueueUpdate{}, true, err
	}
	res, source, update := enqueueIntoRecordLocked(target, normalized, now)
	snapshot := runStateSnapshot(target)
	snapshot.DeliveryMode = types.RunDeliveryModeInterjected
	snapshot.Interjection = &res
	return snapshot, source, update, true, nil
}

// findActiveInterjectionTargetLocked 在持有 s.mu 时为普通消息请求定位同会话活动运行。
func (s *system) findActiveInterjectionTargetLocked(request types.RunRequest) (*runRecord, bool) {
	if isCompactRunRequest(request) || runOriginFromRequest(request) != types.RunOriginMessage {
		return nil, false
	}
	sessionID := strings.TrimSpace(request.SessionID)
	if sessionID == "" {
		return nil, false
	}
	roleID := strings.TrimSpace(request.RoleID)
	workspaceID := strings.TrimSpace(request.WorkspaceID)
	parentMessageID := strings.TrimSpace(request.ParentMessageID)

	candidates := make([]*runRecord, 0, 2)
	for _, record := range s.runs {
		if record == nil || !isActiveRunStatus(record.state.Status) {
			continue
		}
		if strings.TrimSpace(record.state.SessionID) != sessionID {
			continue
		}
		if strings.TrimSpace(record.roleID) != roleID || strings.TrimSpace(record.workspaceID) != workspaceID {
			continue
		}
		candidates = append(candidates, record)
	}
	if len(candidates) == 0 {
		return nil, false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if !candidates[i].state.CreatedAt.Equal(candidates[j].state.CreatedAt) {
			return candidates[i].state.CreatedAt.Before(candidates[j].state.CreatedAt)
		}
		return candidates[i].runID < candidates[j].runID
	})
	if parentMessageID == "" {
		return candidates[len(candidates)-1], true
	}
	for index := len(candidates) - 1; index >= 0; index-- {
		if runTargetsMessageLocked(candidates[index], parentMessageID) {
			return candidates[index], true
		}
	}
	return nil, false
}

// runTargetsMessageLocked 只读取受 s.mu 保护或不可变的运行前沿字段，判断 parentMessageID 是否落在该活动运行的推进线上。
func runTargetsMessageLocked(record *runRecord, messageID string) bool {
	if record == nil || messageID == "" {
		return false
	}
	inputID := strings.TrimSpace(record.state.InputMessageID)
	lastID := strings.TrimSpace(record.state.LastMessageID)
	if messageID == inputID || messageID == lastID {
		return true
	}
	if _, ok := record.liveOwnedMessageIDs[messageID]; ok {
		return true
	}
	// 运行尚在起跑准备阶段（尚未落定首条消息标识）时，同锚点连发自动汇入同一运行。
	if inputID == "" && lastID == "" && strings.TrimSpace(record.requestParentMessageID) == messageID {
		return true
	}
	return false
}

// ListRunInterjections 返回指定运行当前未消费的插话队列只读快照。
func (s *system) ListRunInterjections(ctx context.Context, runID string) (types.RunInterjectionQueueSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return types.RunInterjectionQueueSnapshot{}, runtimeInvalid("list interjections context is cancelled", err)
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return types.RunInterjectionQueueSnapshot{}, runtimeInvalid("run id is required", nil)
	}

	s.mu.Lock()
	record, ok := s.runs[runID]
	if !ok || record == nil {
		s.mu.Unlock()
		return types.RunInterjectionQueueSnapshot{}, runtimeNotFound("run was not found", nil)
	}
	items := snapshotInterjectionItemsLocked(record)
	revision := record.interjectionRevision
	sessionID := record.state.SessionID
	s.mu.Unlock()

	return types.RunInterjectionQueueSnapshot{
		RunID:     runID,
		SessionID: sessionID,
		Revision:  revision,
		Items:     items,
		UpdatedAt: nowUTC(),
	}, nil
}

// RemoveRunInterjection 按条目 ID 撤销一条尚未被消费的插话并广播最新队列状态。
func (s *system) RemoveRunInterjection(ctx context.Context, runID string, interjectionID string) (types.RunInterjectionMutationResult, error) {
	if err := ctx.Err(); err != nil {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("remove interjection context is cancelled", err)
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("run id is required", nil)
	}
	interjectionID = strings.TrimSpace(interjectionID)
	if interjectionID == "" {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("interjection id is required", nil)
	}

	now := nowUTC()
	s.mu.Lock()
	record, err := s.lookupInterjectionTargetLocked(runID)
	if err != nil {
		s.mu.Unlock()
		return types.RunInterjectionMutationResult{}, err
	}
	targetIndex := -1
	for idx, item := range record.interjections {
		if item.id == interjectionID {
			targetIndex = idx
			break
		}
	}
	if targetIndex < 0 {
		s.mu.Unlock()
		return types.RunInterjectionMutationResult{}, runtimeNotFound("queued interjection was not found", nil)
	}
	removed := record.interjections[targetIndex]
	record.interjections = append(record.interjections[:targetIndex], record.interjections[targetIndex+1:]...)
	record.interjectionRevision++
	removedView := interjectionItemView(removed)
	items := snapshotInterjectionItemsLocked(record)
	revision := record.interjectionRevision
	sessionID := record.state.SessionID
	source := eventSourceFromRecord(record)
	update := buildInterjectionQueueUpdateLocked(record, types.RunInterjectionActionRemoved, items, nil, "", now)
	s.mu.Unlock()

	s.publish(source, types.RunEventTypeInterjectionQueueUpdated, update)
	return types.RunInterjectionMutationResult{
		RunID:     runID,
		SessionID: sessionID,
		Item:      &removedView,
		Revision:  revision,
		Items:     items,
		UpdatedAt: now,
	}, nil
}

// ClearRunInterjections 清空指定活动运行全部尚未消费的插话并广播最新队列状态。
func (s *system) ClearRunInterjections(ctx context.Context, runID string) (types.RunInterjectionMutationResult, error) {
	if err := ctx.Err(); err != nil {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("clear interjections context is cancelled", err)
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return types.RunInterjectionMutationResult{}, runtimeInvalid("run id is required", nil)
	}

	now := nowUTC()
	s.mu.Lock()
	record, err := s.lookupInterjectionTargetLocked(runID)
	if err != nil {
		s.mu.Unlock()
		return types.RunInterjectionMutationResult{}, err
	}
	hadItems := len(record.interjections) > 0
	record.interjections = nil
	if hadItems {
		record.interjectionRevision++
	}
	items := []types.RunInterjectionItem{}
	revision := record.interjectionRevision
	sessionID := record.state.SessionID
	source := eventSourceFromRecord(record)
	var update *types.RunInterjectionQueueUpdate
	if hadItems {
		built := buildInterjectionQueueUpdateLocked(record, types.RunInterjectionActionCleared, items, nil, "", now)
		update = &built
	}
	s.mu.Unlock()

	if update != nil {
		s.publish(source, types.RunEventTypeInterjectionQueueUpdated, *update)
	}
	return types.RunInterjectionMutationResult{
		RunID:     runID,
		SessionID: sessionID,
		Revision:  revision,
		Items:     items,
		UpdatedAt: now,
	}, nil
}

// lookupInterjectionTargetLocked 在持有 s.mu 时校验运行存在、可插话且处于活动态。
func (s *system) lookupInterjectionTargetLocked(runID string) (*runRecord, error) {
	record, ok := s.runs[runID]
	if !ok || record == nil {
		return nil, runtimeNotFound("run was not found", nil)
	}
	if record.isCompactRun || strings.TrimSpace(record.commandName) != "" {
		return nil, runtimeInterjectionUnsupported("current run does not accept interjections", nil)
	}
	if !isActiveRunStatus(record.state.Status) {
		return nil, runtimeRunNotActive("run is no longer active", nil)
	}
	return record, nil
}

// drainTurnSafePoint 是回合结束后的唯一安全点：
// 若同时存在就绪的异步工具结果和待消费插话队列，严格先回灌异步工具结果，
// 再把此刻积攒的全部插话按发送顺序逐条落为独立的用户消息。
func (s *system) drainTurnSafePoint(ctx context.Context, record *runRecord, contextSession *types.Session) (bool, error) {
	flushedAsync, err := s.flushAsyncToolResults(ctx, record, contextSession)
	if err != nil {
		return flushedAsync, err
	}
	consumedInterjections, err := s.consumeQueuedInterjections(ctx, record, contextSession)
	if err != nil {
		return flushedAsync || consumedInterjections, err
	}
	return flushedAsync || consumedInterjections, nil
}

type interjectionConsumeSnapshot struct {
	sessionMessagesLen     int
	contextMessagesLen     int
	messageParent          types.Message
	inputMessageID         string
	lastMessageID          string
	activeAssistantID      string
	forceNewAssistantReply bool
	forceBranchReply       bool
}

func captureInterjectionConsumeSnapshot(record *runRecord, contextSession *types.Session) interjectionConsumeSnapshot {
	contextLen := 0
	if contextSession != nil {
		contextLen = len(contextSession.Messages)
	}
	return interjectionConsumeSnapshot{
		sessionMessagesLen:     len(record.session.Messages),
		contextMessagesLen:     contextLen,
		messageParent:          record.messageParent,
		inputMessageID:         record.inputMessageID,
		lastMessageID:          record.lastMessageID,
		activeAssistantID:      record.activeAssistantID,
		forceNewAssistantReply: record.forceNewAssistantReply,
		forceBranchReply:       record.forceBranchReply,
	}
}

func (s *system) rollbackInterjectionConsume(record *runRecord, contextSession *types.Session, snap interjectionConsumeSnapshot, appendedIDs []string, batch []queuedInterjection) {
	if record == nil {
		return
	}
	if snap.sessionMessagesLen <= len(record.session.Messages) {
		record.session.Messages = record.session.Messages[:snap.sessionMessagesLen]
	}
	for _, id := range appendedIDs {
		delete(record.ownedMessageIDs, id)
	}
	record.messageParent = snap.messageParent
	record.inputMessageID = snap.inputMessageID
	record.lastMessageID = snap.lastMessageID
	record.activeAssistantID = snap.activeAssistantID
	record.forceNewAssistantReply = snap.forceNewAssistantReply
	record.forceBranchReply = snap.forceBranchReply
	if contextSession != nil && snap.contextMessagesLen <= len(contextSession.Messages) {
		contextSession.Messages = contextSession.Messages[:snap.contextMessagesLen]
	}
	// 落盘失败时把未落定的插话重新放回队头，确保紧随其后的失败终态能完整退回客户端。
	s.mu.Lock()
	record.interjections = append(batch, record.interjections...)
	s.mu.Unlock()
}

// consumeQueuedInterjections 在安全点一次性取出当前积攒的全部插话，
// 按发送顺序逐条持久化为独立的用户消息并广播更新；落盘失败则完整回滚并放回队头。
func (s *system) consumeQueuedInterjections(ctx context.Context, record *runRecord, contextSession *types.Session) (bool, error) {
	if record == nil {
		return false, nil
	}
	s.mu.Lock()
	if len(record.interjections) == 0 {
		s.mu.Unlock()
		return false, nil
	}
	batch := record.interjections
	record.interjections = nil
	s.mu.Unlock()

	snap := captureInterjectionConsumeSnapshot(record, contextSession)
	appendedMessages := make([]types.Message, 0, len(batch))
	appendedIDs := make([]string, 0, len(batch))

	for _, item := range batch {
		storedAttachments, err := s.saveRunAttachments(ctx, record.session, item.attachments)
		if err != nil {
			s.rollbackInterjectionConsume(record, contextSession, snap, appendedIDs, batch)
			return false, err
		}
		message := userMessage(item.message)
		message.Attachments = storedAttachments
		appendRunMessage(record, message)
		persisted := record.messageParent
		appendedMessages = append(appendedMessages, persisted)
		appendedIDs = append(appendedIDs, persisted.ID)
		if contextSession != nil {
			*contextSession = appendMessage(*contextSession, persisted)
		}
	}

	record.activeAssistantID = ""
	record.forceNewAssistantReply = true
	record.forceBranchReply = false
	record.inputMessageID = record.messageParent.ID
	resetRunTurnModelFacts(record)

	if err := s.setRunMessageIDs(record.runID, record.inputMessageID, record.lastMessageID); err != nil {
		s.rollbackInterjectionConsume(record, contextSession, snap, appendedIDs, batch)
		return false, err
	}
	if err := s.saveRunSession(ctx, record, types.RunStatusRunning); err != nil {
		s.rollbackInterjectionConsume(record, contextSession, snap, appendedIDs, batch)
		return false, err
	}

	now := nowUTC()
	s.mu.Lock()
	record.interjectionRevision++
	remaining := snapshotInterjectionItemsLocked(record)
	source := eventSourceFromRecord(record)
	update := buildInterjectionQueueUpdateLocked(record, types.RunInterjectionActionConsumed, remaining, nil, "", now)
	s.mu.Unlock()

	s.publish(source, types.RunEventTypeInterjectionQueueUpdated, update)
	for _, msg := range appendedMessages {
		s.publishRunMessageUpdate(record, "run_message_update", msg)
	}
	return true, nil
}

// drainReturnedInterjectionsLocked 在运行进入取消或失败终态时清空队列并构造退回事件载荷。
// 调用方须持有 s.mu。
func drainReturnedInterjectionsLocked(record *runRecord, status types.RunStatus, now time.Time) *types.RunInterjectionQueueUpdate {
	if record == nil || len(record.interjections) == 0 {
		return nil
	}
	returned := make([]types.ReturnedRunInterjection, 0, len(record.interjections))
	for _, entry := range record.interjections {
		returned = append(returned, types.ReturnedRunInterjection{
			ID:          entry.id,
			Message:     entry.message,
			Attachments: cloneRunAttachments(entry.attachments),
			CreatedAt:   entry.createdAt,
		})
	}
	record.interjections = nil
	record.interjectionRevision++
	update := buildInterjectionQueueUpdateLocked(record, types.RunInterjectionActionReturned, []types.RunInterjectionItem{}, returned, string(status), now)
	return &update
}

func buildInterjectionQueueUpdateLocked(record *runRecord, action types.RunInterjectionAction, items []types.RunInterjectionItem, returned []types.ReturnedRunInterjection, reason string, now time.Time) types.RunInterjectionQueueUpdate {
	if items == nil {
		items = []types.RunInterjectionItem{}
	}
	return types.RunInterjectionQueueUpdate{
		RunID:         record.runID,
		RoleID:        record.roleID,
		WorkspaceID:   record.workspaceID,
		SessionID:     record.state.SessionID,
		Action:        action,
		Revision:      record.interjectionRevision,
		Items:         items,
		ReturnedItems: returned,
		Reason:        reason,
		UpdatedAt:     now,
	}
}

func snapshotInterjectionItemsLocked(record *runRecord) []types.RunInterjectionItem {
	if record == nil || len(record.interjections) == 0 {
		return []types.RunInterjectionItem{}
	}
	items := make([]types.RunInterjectionItem, 0, len(record.interjections))
	for _, entry := range record.interjections {
		items = append(items, interjectionItemView(entry))
	}
	return items
}

func interjectionItemView(entry queuedInterjection) types.RunInterjectionItem {
	return types.RunInterjectionItem{
		ID:          entry.id,
		Message:     entry.message,
		Attachments: summarizeRunAttachments(entry.attachments),
		CreatedAt:   entry.createdAt,
	}
}

func summarizeRunAttachments(attachments []types.RunAttachment) []types.RunInterjectionAttachmentSummary {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]types.RunInterjectionAttachmentSummary, 0, len(attachments))
	for _, att := range attachments {
		out = append(out, types.RunInterjectionAttachmentSummary{
			Kind: att.Kind,
			Name: att.Name,
			Mime: att.Mime,
		})
	}
	return out
}

func cloneRunAttachments(attachments []types.RunAttachment) []types.RunAttachment {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]types.RunAttachment, len(attachments))
	copy(out, attachments)
	return out
}

func normalizeAndValidateInterjectionRequest(request types.RunInterjectionRequest) (types.RunInterjectionRequest, error) {
	message := strings.TrimSpace(request.Message)
	if _, hasCommand, _ := parseRuntimeSlashCommand(message); hasCommand {
		return types.RunInterjectionRequest{}, runtimeInvalid("slash commands are not supported in mid-run interjections", nil)
	}
	attachments, err := normalizeAndValidateInterjectionAttachments(request.Attachments)
	if err != nil {
		return types.RunInterjectionRequest{}, err
	}
	if message == "" && len(attachments) == 0 {
		return types.RunInterjectionRequest{}, runtimeInvalid("interjection requires message text or at least one attachment", nil)
	}
	return types.RunInterjectionRequest{
		Message:     message,
		Attachments: attachments,
	}, nil
}

func normalizeAndValidateInterjectionAttachments(attachments []types.RunAttachment) ([]types.RunAttachment, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	normalized := make([]types.RunAttachment, 0, len(attachments))
	for _, raw := range attachments {
		kind := strings.ToLower(strings.TrimSpace(raw.Kind))
		if kind != "image" {
			return nil, runtimeInvalid("interjection attachment must be an image", nil)
		}
		dataURL := strings.TrimSpace(raw.DataURL)
		mime, err := validateInterjectionImageDataURL(dataURL)
		if err != nil {
			return nil, runtimeInvalid("interjection image attachment must be a valid png, jpg, webp, or gif data url", err)
		}
		name := strings.Join(strings.Fields(raw.Name), " ")
		if name == "" {
			name = "图片"
		}
		normalized = append(normalized, types.RunAttachment{
			Kind:    "image",
			Name:    name,
			Mime:    mime,
			DataURL: dataURL,
		})
	}
	return normalized, nil
}

func validateInterjectionImageDataURL(dataURL string) (string, error) {
	match := interjectionImageDataURLPattern.FindStringSubmatch(dataURL)
	if match == nil {
		return "", runtimeInvalid("invalid image data url", nil)
	}
	mime := strings.ToLower(strings.TrimSpace(match[1]))
	if mime == "image/jpg" {
		mime = "image/jpeg"
	}
	rawBase64 := strings.ReplaceAll(strings.ReplaceAll(match[3], "\r", ""), "\n", "")
	payload, err := base64.StdEncoding.DecodeString(rawBase64)
	if err != nil || len(payload) == 0 {
		return "", runtimeInvalid("invalid image base64 payload", err)
	}
	return mime, nil
}
