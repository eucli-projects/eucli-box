package agentruntime

import (
	"context"
	"sync"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

// TestStartRun_AutoInterjectsIntoActiveSessionTail 钉住根系唯一规律：
// 只要向一个仍在运行的会话主线发普通消息（不指定历史分叉父节点），StartRun 必须在锁内原子汇入
// 该活动运行的插话队列，返回同一 runID 与 interjected 投递态，而不是另起第二条并发运行。
func TestStartRun_AutoInterjectsIntoActiveSessionTail(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "first reply"},
		{ID: "m2", Content: "second reply with interjection"},
	}
	system := newTestRuntime(t, fakes, Config{})

	state1, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "initial prompt",
	})
	if err != nil {
		t.Fatalf("StartRun(1) error = %v", err)
	}
	if state1.DeliveryMode != types.RunDeliveryModeStarted || state1.Interjection != nil {
		t.Fatalf("state1 delivery = %q interjection=%#v", state1.DeliveryMode, state1.Interjection)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	state2, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:      "developer",
		SessionID:   state1.SessionID,
		Stream:      types.BoolPtr(false),
		Message:     "顺便检查配置",
		Attachments: []types.RunAttachment{{Kind: "image", Name: "cfg.png", DataURL: testInterjectionPNGDataURL}},
	})
	if err != nil {
		t.Fatalf("StartRun(2) error = %v", err)
	}
	if state2.ID != state1.ID {
		t.Fatalf("state2.ID = %q, want same active run %q", state2.ID, state1.ID)
	}
	if state2.DeliveryMode != types.RunDeliveryModeInterjected {
		t.Fatalf("state2.DeliveryMode = %q, want %q", state2.DeliveryMode, types.RunDeliveryModeInterjected)
	}
	if state2.Interjection == nil || state2.Interjection.Item == nil || state2.Interjection.Item.Message != "顺便检查配置" || len(state2.Interjection.Items) != 1 {
		t.Fatalf("state2.Interjection = %#v", state2.Interjection)
	}

	close(blockTurn1)
	final := waitRun(t, system, state1.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", fakes.provider.callCount())
	}

	session := fakes.storage.lastSession()
	if len(session.Messages) != 4 {
		t.Fatalf("messages count = %d, want 4: %#v", len(session.Messages), session.Messages)
	}
	if session.Messages[2].Type != "user" || session.Messages[2].Content != "顺便检查配置" || len(session.Messages[2].Attachments) != 1 {
		t.Fatalf("interjection message = %#v", session.Messages[2])
	}
	if session.Messages[2].ParentMessageID != session.Messages[1].ID || session.Messages[3].ParentMessageID != session.Messages[2].ID {
		t.Fatalf("message chain broken: %#v", session.Messages)
	}
}

// TestStartRun_AutoInterjectsWhenParentMessageIsOnActiveRunFrontier 钉住前端带当前节点发送时的自动插话：
// 当调用方携带的 parentMessageId 落在活动运行的前沿节点（输入消息或最新产出助手消息）上时，
// 同样原子汇入该运行的插话队列，绝不误判成分叉。
func TestStartRun_AutoInterjectsWhenParentMessageIsOnActiveRunFrontier(t *testing.T) {
	fakes := newRuntimeFakes()
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "round 1"},
		{ID: "m2", Content: "round 2"},
	}
	system := newTestRuntime(t, fakes, Config{})

	state1, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:  "developer",
		Stream:  types.BoolPtr(false),
		Message: "question",
	})
	if err != nil {
		t.Fatalf("StartRun(1) error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	state2, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:          "developer",
		SessionID:       state1.SessionID,
		ParentMessageID: state1.InputMessageID,
		Stream:          types.BoolPtr(false),
		Message:         "补充约束",
	})
	if err != nil {
		t.Fatalf("StartRun(2) error = %v", err)
	}
	if state2.ID != state1.ID || state2.DeliveryMode != types.RunDeliveryModeInterjected {
		t.Fatalf("state2 = id:%q mode:%q, want interjected into %q", state2.ID, state2.DeliveryMode, state1.ID)
	}

	close(blockTurn1)
	final := waitRun(t, system, state1.ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	if fakes.provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", fakes.provider.callCount())
	}
}

// TestStartRun_ExplicitHistoricalAncestorParentForksParallelBranch 钉住显式分叉不受破坏：
// 当调用方显式指定活动运行之前的历史祖先节点作为 parentMessageId 时，必须另起平行分支运行，不得吞成插话。
func TestStartRun_ExplicitHistoricalAncestorParentForksParallelBranch(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/sess-fork"] = types.Session{
		ID:     "sess-fork",
		RoleID: "developer",
		Title:  "Fork",
		Status: string(types.RunStatusCompleted),
		Messages: []types.Message{
			{ID: "u0", Type: "user", Content: "root", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a0", Type: "assistant", Content: "root reply", ParentMessageID: "u0", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
		},
		CreatedAt:  now,
		UpdatedAt:  now.Add(time.Second),
		LastActive: now.Add(time.Second),
	}
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "main branch reply"},
		{ID: "m2", Content: "fork branch reply"},
	}
	system := newTestRuntime(t, fakes, Config{})

	run1, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-fork",
		Stream:    types.BoolPtr(false),
		Message:   "continue main",
	})
	if err != nil {
		t.Fatalf("StartRun(run1) error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	run2, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:          "developer",
		SessionID:       "sess-fork",
		ParentMessageID: "u0",
		Stream:          types.BoolPtr(false),
		Message:         "fork from u0",
	})
	if err != nil {
		t.Fatalf("StartRun(run2) error = %v", err)
	}
	if run2.ID == run1.ID || run2.DeliveryMode != types.RunDeliveryModeStarted {
		t.Fatalf("run2 = id:%q mode:%q, want new started branch run distinct from %q", run2.ID, run2.DeliveryMode, run1.ID)
	}

	close(blockTurn1)
	waitRun(t, system, run1.ID)
	waitRun(t, system, run2.ID)
}

// TestStartRun_RejectsInterjectionWhenCompactRunIsActive 钉住不可插话运行保护：
// 会话正在执行 /compact 时发来普通消息，StartRun 必须以 runtime.interjection_unsupported 明确拒绝，
// 绝不静默另起并发运行破坏压缩边界。
func TestStartRun_RejectsInterjectionWhenCompactRunIsActive(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.compressionConfig = types.ContextCompressionConfig{
		Coordinate:           types.ModelCoordinate{Kind: "provider", ProviderID: "p1", ModelID: "m1"},
		RetainRecentMessages: 1,
	}
	fakes.storage.sessions["developer/sess-compact"] = types.Session{
		ID:     "sess-compact",
		RoleID: "developer",
		Title:  "Compact",
		Status: string(types.RunStatusCompleted),
		Messages: []types.Message{
			{ID: "u1", Type: "user", Content: "m1", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", Type: "assistant", Content: "r1", ParentMessageID: "u1", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
			{ID: "u2", Type: "user", Content: "m2", ParentMessageID: "a1", BranchID: "main", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now.Add(2 * time.Second)},
		},
		CreatedAt:  now,
		UpdatedAt:  now.Add(2 * time.Second),
		LastActive: now.Add(2 * time.Second),
	}
	blockCompact := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockCompact}
	fakes.provider.responses = []types.ModelResponse{{ID: "m1", Content: "summary"}}
	system := newTestRuntime(t, fakes, Config{})

	compactRun, err := system.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-compact",
		Message:   "/compact",
	})
	if err != nil {
		t.Fatalf("StartRun(/compact) error = %v", err)
	}
	waitProviderCallCount(t, fakes.provider, 1, 2*time.Second)

	_, err = system.StartRun(context.Background(), types.RunRequest{
		RoleID:    "developer",
		SessionID: "sess-compact",
		Message:   "hello during compact",
	})
	assertAppErrorCode(t, err, "runtime.interjection_unsupported")

	close(blockCompact)
	waitRun(t, system, compactRun.ID)
}

// TestStartRun_ConcurrentSameSessionCallsCoalesceAtomically 钉住同毫秒并发竞态：
// 两个调用方同时向同一空闲会话发消息，只允许一条起跑，另一条在同一把锁内原子转入插话队列，
// 绝不撞出两条并行运行。
func TestStartRun_ConcurrentSameSessionCallsCoalesceAtomically(t *testing.T) {
	fakes := newRuntimeFakes()
	now := time.Now().UTC()
	fakes.storage.sessions["developer/sess-race"] = types.Session{
		ID:     "sess-race",
		RoleID: "developer",
		Title:  "Race",
		Status: string(types.RunStatusCompleted),
		Messages: []types.Message{
			{ID: "u0", Type: "user", Content: "hi", BranchID: "main", CreatedAt: now, UpdatedAt: now},
			{ID: "a0", Type: "assistant", Content: "hello", ParentMessageID: "u0", BranchID: "main", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
		},
		CreatedAt:  now,
		UpdatedAt:  now.Add(time.Second),
		LastActive: now.Add(time.Second),
	}
	blockTurn1 := make(chan struct{})
	fakes.provider.callBlocks = []chan struct{}{blockTurn1}
	fakes.provider.responses = []types.ModelResponse{
		{ID: "m1", Content: "reply 1"},
		{ID: "m2", Content: "reply 2"},
	}
	system := newTestRuntime(t, fakes, Config{})

	startGate := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]types.RunState, 2)
	errs := make([]error, 2)
	messages := []string{"concurrent A", "concurrent B"}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			results[idx], errs[idx] = system.StartRun(context.Background(), types.RunRequest{
				RoleID:    "developer",
				SessionID: "sess-race",
				Stream:    types.BoolPtr(false),
				Message:   messages[idx],
			})
		}(i)
	}
	close(startGate)
	wg.Wait()
	close(blockTurn1)

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent StartRun(%d) error = %v", i, err)
		}
	}
	if results[0].ID == "" || results[0].ID != results[1].ID {
		t.Fatalf("expected single coalesced runID, got %q and %q (modes: %q, %q)", results[0].ID, results[1].ID, results[0].DeliveryMode, results[1].DeliveryMode)
	}
	startedCount := 0
	interjectedCount := 0
	for _, r := range results {
		switch r.DeliveryMode {
		case types.RunDeliveryModeStarted:
			startedCount++
		case types.RunDeliveryModeInterjected:
			interjectedCount++
		}
	}
	if startedCount != 1 || interjectedCount != 1 {
		t.Fatalf("delivery modes = (%q, %q), want 1 started + 1 interjected", results[0].DeliveryMode, results[1].DeliveryMode)
	}

	final := waitRun(t, system, results[0].ID)
	if final.Status != types.RunStatusCompleted {
		t.Fatalf("final status = %s reason=%s", final.Status, final.Reason)
	}
	session := fakes.storage.lastSession()
	if len(session.Messages) != 6 {
		t.Fatalf("messages count = %d, want 6 (u0,a0,u1,a1,u2,a2): %#v", len(session.Messages), session.Messages)
	}
}

// TestDeliverToolMessage_MidRunSubagentAutoInterjectsAndAwaitsReply 钉住子代理自然涌现的运行中插话能力：
// 当目标子代理会话仍在执行工具回合时，调用方通过标准 DeliverToolMessage 向同一会话再发一条消息，
// 零特判代码即可自动插话进正在运行的子代理，并接续等待它消费插话后的最终回复。
func TestDeliverToolMessage_MidRunSubagentAutoInterjectsAndAwaitsReply(t *testing.T) {
	fakes := newRuntimeFakes()
	toolGate := make(chan struct{})
	fakes.tool.executeBlock = toolGate
	fakes.tool.executeResult = types.ToolResult{
		ID:       "res-1",
		ActionID: "call-1",
		ToolName: "file-reader",
		Status:   types.ToolStatusSuccess,
		Content:  "file content ok",
	}
	fakes.provider.streamResponses = []types.ModelResponse{
		{ID: "m1", Content: "checking files", ToolIntents: []types.ToolIntent{{ID: "call-1", ToolName: "file-reader", Arguments: map[string]any{"path": "README.md"}}}},
		{ID: "m2", Content: "已按工具结果和你的插话一并查完配置"},
	}
	system := newTestRuntime(t, fakes, Config{})

	// 子代理第一趟：起跑并进入工具执行
	accepted1, err := system.DeliverToolMessage(context.Background(), types.ToolMessageRequest{
		RoleID:  "developer",
		Message: "先帮我读 README",
	})
	if err != nil {
		t.Fatalf("DeliverToolMessage(1) error = %v", err)
	}
	if accepted1.Status != types.ToolMessageStatusAccepted || accepted1.SessionID == "" || accepted1.RunID == "" {
		t.Fatalf("accepted1 = %#v", accepted1)
	}

	// 等待子代理进入工具执行中
	deadline := time.Now().Add(3 * time.Second)
	for {
		fakes.tool.mu.Lock()
		active := fakes.tool.activeExecutions
		fakes.tool.mu.Unlock()
		if active > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for subagent tool execution")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 子代理仍在执行工具期间，向同一子代理会话直接发送插话！
	accepted2, err := system.DeliverToolMessage(context.Background(), types.ToolMessageRequest{
		RoleID:    "developer",
		SessionID: accepted1.SessionID,
		Message:   "顺便把配置也看一下",
	})
	if err != nil {
		t.Fatalf("DeliverToolMessage(2) error = %v", err)
	}
	if accepted2.Status != types.ToolMessageStatusAccepted {
		t.Fatalf("accepted2 status = %q, want accepted", accepted2.Status)
	}
	if accepted2.RunID != accepted1.RunID {
		t.Fatalf("accepted2.RunID = %q, want interjected into active run %q", accepted2.RunID, accepted1.RunID)
	}

	// 放行工具，子代理在安全点消费插话并完成新一轮回复
	close(toolGate)

	replied2, err := system.DeliverToolMessage(context.Background(), types.ToolMessageRequest{
		RoleID:      "developer",
		SessionID:   accepted2.SessionID,
		ResumeRunID: accepted2.RunID,
	})
	if err != nil {
		t.Fatalf("DeliverToolMessage(resume 2) error = %v", err)
	}
	if replied2.Status != types.ToolMessageStatusReplied || replied2.Message != "已按工具结果和你的插话一并查完配置" {
		t.Fatalf("replied2 = %#v", replied2)
	}

	// 验证模型第二轮确实同时看到了工具结果与子代理插话
	lastReq := fakes.provider.lastRequest()
	sawInterjection := false
	for _, msg := range lastReq.Messages {
		if msg.Role == "user" && msg.Content == "顺便把配置也看一下" {
			sawInterjection = true
		}
	}
	if !sawInterjection {
		t.Fatalf("second model call did not include subagent interjection: %#v", lastReq.Messages)
	}
}
