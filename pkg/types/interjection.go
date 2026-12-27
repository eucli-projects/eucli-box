package types

import "time"

const (
	// RunEventTypeInterjectionQueueUpdated 是运行插话队列变更事件的唯一事件名。
	RunEventTypeInterjectionQueueUpdated = "run_interjection_queue_updated"
)

// RunInterjectionAction 表示一次插话队列状态变更的权威动作种类。
type RunInterjectionAction string

const (
	RunInterjectionActionEnqueued RunInterjectionAction = "enqueued"
	RunInterjectionActionRemoved  RunInterjectionAction = "removed"
	RunInterjectionActionCleared  RunInterjectionAction = "cleared"
	RunInterjectionActionConsumed RunInterjectionAction = "consumed"
	RunInterjectionActionReturned RunInterjectionAction = "returned"
)

// RunInterjectionRequest 是向运行中的对话排入一条插话的请求载荷。
type RunInterjectionRequest struct {
	Message     string          `json:"message,omitempty"`
	Attachments []RunAttachment `json:"attachments,omitempty"`
}

// RunInterjectionAttachmentSummary 是排队列表中展示的轻量附件摘要（不含大体积 DataURL）。
type RunInterjectionAttachmentSummary struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Mime string `json:"mime,omitempty"`
}

// RunInterjectionItem 是插话队列中一条尚未消费的排队条目视图。
type RunInterjectionItem struct {
	ID          string                             `json:"id"`
	Message     string                             `json:"message,omitempty"`
	Attachments []RunInterjectionAttachmentSummary `json:"attachments,omitempty"`
	CreatedAt   time.Time                          `json:"createdAt"`
}

// ReturnedRunInterjection 是运行被取消或失败时退回的未消费插话条目，
// 完整携带原始文本与原始附件（含 DataURL），便于客户端原样回填输入框。
type ReturnedRunInterjection struct {
	ID          string          `json:"id"`
	Message     string          `json:"message,omitempty"`
	Attachments []RunAttachment `json:"attachments,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
}

// RunInterjectionQueueSnapshot 是指定运行当前未消费插话队列的权威快照。
type RunInterjectionQueueSnapshot struct {
	RunID     string                `json:"runId"`
	SessionID string                `json:"sessionId"`
	Revision  uint64                `json:"revision"`
	Items     []RunInterjectionItem `json:"items"`
	UpdatedAt time.Time             `json:"updatedAt"`
}

// RunInterjectionMutationResult 是入队、撤销或清空插话队列后返回的权威结果。
type RunInterjectionMutationResult struct {
	RunID     string                `json:"runId"`
	SessionID string                `json:"sessionId"`
	Item      *RunInterjectionItem  `json:"item,omitempty"`
	Revision  uint64                `json:"revision"`
	Items     []RunInterjectionItem `json:"items"`
	UpdatedAt time.Time             `json:"updatedAt"`
}

// RunInterjectionQueueUpdate 是插话队列实时变更事件的载荷。
type RunInterjectionQueueUpdate struct {
	RunID         string                    `json:"runId"`
	RoleID        string                    `json:"roleId"`
	WorkspaceID   string                    `json:"workspaceId,omitempty"`
	SessionID     string                    `json:"sessionId"`
	Action        RunInterjectionAction     `json:"action"`
	Revision      uint64                    `json:"revision"`
	Items         []RunInterjectionItem     `json:"items"`
	ReturnedItems []ReturnedRunInterjection `json:"returnedItems,omitempty"`
	Reason        string                    `json:"reason,omitempty"`
	UpdatedAt     time.Time                 `json:"updatedAt"`
}
