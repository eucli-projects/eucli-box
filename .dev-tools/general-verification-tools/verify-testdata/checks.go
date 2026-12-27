package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"eucli-box/pkg/datapaths"
	"eucli-box/pkg/types"
)

// runHTTPChecks 逐项核验生成数据在真实业务端 HTTP 接口上的可读性。
func runHTTPChecks(client apiClient, outcome generationOutcome, dataDir string, summary *checkSummary) {
	runCheck(summary, "启动配置画像", func() (string, error) {
		return checkServiceProfile(dataDir, outcome.accessKey)
	})
	runCheck(summary, "供应商列表", func() (string, error) { return checkProviders(client) })
	runCheck(summary, "角色列表", func() (string, error) { return checkRoles(client) })
	runCheck(summary, "模型组列表", func() (string, error) { return checkModelGroups(client) })
	runCheck(summary, "工作区列表", func() (string, error) { return checkWorkspaces(client) })
	runCheck(summary, "多工作桌面列表", func() (string, error) { return checkDesks(client) })
	runCheck(summary, "长期访问 Key 列表", func() (string, error) {
		return checkAccessKeys(client, outcome.accessKeyID)
	})
	runCheck(summary, "占位符库", func() (string, error) { return checkPlaceholders(client) })
	runCheck(summary, "提示词库", func() (string, error) {
		return checkPromptLibrary(client, outcome.roleID)
	})
	runCheck(summary, "任务树", func() (string, error) { return checkTaskTree(client, outcome.roleID) })
	runSessionChecks(client, outcome.roleID, summary)
}

// runCheck 执行单项检查并记录通过或失败。
func runCheck(summary *checkSummary, name string, check func() (string, error)) {
	detail, err := check()
	if err != nil {
		summary.fail(name, err)
		return
	}
	summary.pass(name, detail)
}

// checkServiceProfile 确认业务端启动画像的访问钥匙与生成器产出一致。
func checkServiceProfile(dataDir, accessKey string) (string, error) {
	payload, err := os.ReadFile(datapaths.ServiceProfileFile(dataDir))
	if err != nil {
		return "", fmt.Errorf("读取启动配置画像失败：%w", err)
	}
	var profile struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(payload, &profile); err != nil {
		return "", fmt.Errorf("解析启动配置画像失败：%w", err)
	}
	if profile.Key != accessKey {
		return "", errors.New("启动配置画像的访问钥匙与生成器 accessKey 不一致")
	}
	return "画像访问钥匙与生成器 accessKey 一致", nil
}

func checkProviders(client apiClient) (string, error) {
	var providers []types.Provider
	if err := client.getInto("/api/providers", &providers); err != nil {
		return "", err
	}
	if len(providers) < 4 {
		return "", fmt.Errorf("供应商数量 = %d，期望至少 4", len(providers))
	}
	return fmt.Sprintf("共 %d 个供应商", len(providers)), nil
}

func checkRoles(client apiClient) (string, error) {
	var roles []types.Role
	if err := client.getInto("/api/roles", &roles); err != nil {
		return "", err
	}
	if len(roles) < 4 {
		return "", fmt.Errorf("角色数量 = %d，期望至少 4", len(roles))
	}
	return fmt.Sprintf("共 %d 个角色", len(roles)), nil
}

func checkModelGroups(client apiClient) (string, error) {
	var groups []types.ModelGroup
	if err := client.getInto("/api/model-groups", &groups); err != nil {
		return "", err
	}
	if len(groups) < 3 {
		return "", fmt.Errorf("模型组数量 = %d，期望至少 3", len(groups))
	}
	return fmt.Sprintf("共 %d 个模型组", len(groups)), nil
}

func checkWorkspaces(client apiClient) (string, error) {
	var workspaces []types.Workspace
	if err := client.getInto("/api/workspaces", &workspaces); err != nil {
		return "", err
	}
	if len(workspaces) < 2 {
		return "", fmt.Errorf("工作区数量 = %d，期望至少 2", len(workspaces))
	}
	return fmt.Sprintf("共 %d 个工作区", len(workspaces)), nil
}

func checkDesks(client apiClient) (string, error) {
	var desks types.SessionDesks
	if err := client.getInto("/api/sessions/desks", &desks); err != nil {
		return "", err
	}
	if len(desks.Desks) < 3 {
		return "", fmt.Errorf("工作桌面数量 = %d，期望至少 3", len(desks.Desks))
	}
	if desks.Desks[0].ID != types.DefaultSessionDeskID {
		return "", fmt.Errorf("首张桌面 ID = %q，期望 %q", desks.Desks[0].ID, types.DefaultSessionDeskID)
	}
	groupCount := 0
	coloredExtra := 0
	for i, desk := range desks.Desks {
		if strings.TrimSpace(desk.Name) == "" {
			return "", fmt.Errorf("第 %d 张桌面缺少名称", i)
		}
		if i > 0 && strings.TrimSpace(desk.Color) != "" {
			coloredExtra++
		}
		for _, item := range desk.Items {
			if item.Type == types.SessionDeskItemGroup && item.Group != nil {
				groupCount++
			}
		}
	}
	if coloredExtra < 2 || groupCount < 4 {
		return "", fmt.Errorf("多工作桌面骨架不完整：带色扩展桌面=%d，分组=%d", coloredExtra, groupCount)
	}
	return fmt.Sprintf("共 %d 张桌面（含 %d 个分组）", len(desks.Desks), groupCount), nil
}

func checkAccessKeys(client apiClient, accessKeyID string) (string, error) {
	var keys []types.PersistentKeyView
	if err := client.getInto("/api/access/persistent-keys", &keys); err != nil {
		return "", err
	}
	for _, key := range keys {
		if key.ID != accessKeyID {
			continue
		}
		if !key.Enabled {
			return "", fmt.Errorf("生成器访问 Key %s 未启用", accessKeyID)
		}
		return "列表包含生成器访问 Key " + accessKeyID, nil
	}
	return "", fmt.Errorf("长期访问 Key 列表缺少生成器访问 Key %s", accessKeyID)
}

func checkPlaceholders(client apiClient) (string, error) {
	var library types.PlaceholderLibrary
	if err := client.getInto("/api/placeholders", &library); err != nil {
		return "", err
	}
	if len(library.Placeholders) == 0 {
		return "", errors.New("占位符库为空")
	}
	return fmt.Sprintf("共 %d 个占位符", len(library.Placeholders)), nil
}

func checkPromptLibrary(client apiClient, roleID string) (string, error) {
	path := "/api/prompt-library/" + types.PromptScopeRole + "?ownerId=" + url.QueryEscape(roleID)
	var library types.PromptLibrary
	if err := client.getInto(path, &library); err != nil {
		return "", err
	}
	if len(library.Prompts) == 0 {
		return "", errors.New("角色作用域提示词库为空")
	}
	return fmt.Sprintf("角色作用域共 %d 条提示词", len(library.Prompts)), nil
}

func checkTaskTree(client apiClient, roleID string) (string, error) {
	path := "/api/tasks/" + types.TaskScopeRole + "?ownerId=" + url.QueryEscape(roleID)
	var tree types.TaskTree
	if err := client.getInto(path, &tree); err != nil {
		return "", err
	}
	if len(tree.Tasks) == 0 {
		return "", errors.New("角色作用域任务树为空")
	}
	return fmt.Sprintf("角色作用域共 %d 个根任务", len(tree.Tasks)), nil
}

// sessionCatalog 是角色会话清单中验收所需的两类会话标识。
type sessionCatalog struct {
	richIDs  map[string]string
	customID string
}

// runSessionChecks 核验会话清单、高质量渲染内容与定向注入内容。
func runSessionChecks(client apiClient, roleID string, summary *checkSummary) {
	catalog, err := loadSessionCatalog(client, roleID)
	if err != nil {
		summary.fail("角色会话清单", err)
		return
	}
	summary.pass("角色会话清单", fmt.Sprintf("含 %d 类高质量会话与 1 个定制注入会话", len(catalog.richIDs)))
	runCheck(summary, "高质量渲染会话内容", func() (string, error) {
		return checkRichSessionContent(client, roleID, catalog.richIDs)
	})
	runCheck(summary, "定制注入会话内容", func() (string, error) {
		return checkInjectedSessionContent(client, roleID, catalog.customID)
	})
}

// loadSessionCatalog 读取角色会话清单并定位 4 类高质量会话与定制注入会话。
func loadSessionCatalog(client apiClient, roleID string) (sessionCatalog, error) {
	var sessions []types.SessionSummary
	path := "/api/roles/" + url.PathEscape(roleID) + "/sessions"
	if err := client.getInto(path, &sessions); err != nil {
		return sessionCatalog{}, err
	}
	catalog := sessionCatalog{richIDs: make(map[string]string, len(richSessionTitleMarkers))}
	for _, session := range sessions {
		for _, marker := range richSessionTitleMarkers {
			if strings.Contains(session.Title, marker) {
				catalog.richIDs[marker] = session.ID
			}
		}
		if session.Title == customSessionTitle {
			catalog.customID = session.ID
		}
	}
	var missing []string
	for _, marker := range richSessionTitleMarkers {
		if _, ok := catalog.richIDs[marker]; !ok {
			missing = append(missing, marker)
		}
	}
	if len(missing) > 0 {
		return sessionCatalog{}, fmt.Errorf("缺少高质量会话：%s", strings.Join(missing, "、"))
	}
	if catalog.customID == "" {
		return sessionCatalog{}, fmt.Errorf("缺少增量注入会话 %q", customSessionTitle)
	}
	return catalog, nil
}

// checkRichSessionContent 逐个读回高质量会话，核对消息正文、工具部件、分支标识与附件。
func checkRichSessionContent(client apiClient, roleID string, sessionIDs map[string]string) (string, error) {
	sawContent := false
	sawToolPart := false
	sawBranch := false
	sawAttachment := false
	for marker, sessionID := range sessionIDs {
		session, err := loadSession(client, roleID, sessionID)
		if err != nil {
			return "", fmt.Errorf("%s：%w", marker, err)
		}
		if len(session.Messages) == 0 {
			return "", fmt.Errorf("%s 没有消息", marker)
		}
		for _, message := range session.Messages {
			if strings.TrimSpace(message.Content) != "" {
				sawContent = true
			}
			if message.BranchID != "" && message.BranchID != "main" {
				sawBranch = true
			}
			if len(message.Attachments) > 0 {
				sawAttachment = true
			}
			for _, part := range message.Parts {
				if part.Type == "tool" && part.Result != nil {
					sawToolPart = true
				}
			}
		}
	}
	if !sawContent {
		return "", errors.New("高质量会话没有可读的消息正文")
	}
	if !sawToolPart {
		return "", errors.New("高质量会话缺少结构化工具部件")
	}
	if !sawBranch {
		return "", errors.New("高质量会话缺少独立分支标识")
	}
	if !sawAttachment {
		return "", errors.New("高质量会话缺少多模态附件")
	}
	return "4 类会话的消息正文、工具部件、分支标识与附件均可读", nil
}

// checkInjectedSessionContent 读回定制会话，核对正文、思考部件、分支、父链与错误样本。
func checkInjectedSessionContent(client apiClient, roleID, sessionID string) (string, error) {
	session, err := loadSession(client, roleID, sessionID)
	if err != nil {
		return "", err
	}
	if len(session.Messages) != 4 {
		return "", fmt.Errorf("定制会话消息数 = %d，期望 4", len(session.Messages))
	}
	sawReasoning := false
	sawBranch := false
	sawParent := false
	sawError := false
	for _, message := range session.Messages {
		if strings.TrimSpace(message.Content) == "" {
			return "", errors.New("定制会话存在空正文消息")
		}
		if message.BranchID == customBranchID {
			sawBranch = true
		}
		if message.ParentMessageID != "" {
			sawParent = true
		}
		if message.Error != nil {
			sawError = true
		}
		for _, part := range message.Parts {
			if part.Type == "reasoning" && strings.TrimSpace(part.Text) != "" {
				sawReasoning = true
			}
		}
	}
	if !sawReasoning {
		return "", errors.New("定制会话缺少思考部件")
	}
	if !sawBranch {
		return "", fmt.Errorf("定制会话缺少分支标识 %s", customBranchID)
	}
	if !sawParent {
		return "", errors.New("定制会话缺少父子消息链")
	}
	if !sawError {
		return "", errors.New("定制会话缺少注入的错误样本")
	}
	return "定制会话的正文、思考部件、分支、父链与错误样本均可读", nil
}

// loadSession 读回单个会话的完整事实。
func loadSession(client apiClient, roleID, sessionID string) (types.Session, error) {
	path := "/api/roles/" + url.PathEscape(roleID) + "/sessions/" + url.PathEscape(sessionID)
	var session types.Session
	if err := client.getInto(path, &session); err != nil {
		return types.Session{}, err
	}
	return session, nil
}

// apiClient 直连租约 api 端口，统一携带生成器产出的长期访问 Key。
type apiClient struct {
	baseURL string
	key     string
	client  *http.Client
}

// newAPIClient 依赖隔离会话分配的 api 端口构造直连客户端。
func newAPIClient(ports map[string]int, accessKey string) (apiClient, error) {
	port := ports["api"]
	if port < 1 || port > 65535 {
		return apiClient{}, fmt.Errorf("隔离会话 api 端口 = %d，非法", port)
	}
	return apiClient{
		baseURL: "http://127.0.0.1:" + strconv.Itoa(port),
		key:     accessKey,
		client:  &http.Client{Timeout: apiTimeout},
	}, nil
}

// getInto 发起 GET 请求并把统一信封中的 data 解码到 target。
func (c apiClient) getInto(path string, target any) error {
	data, err := c.get(path)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("GET %s 响应缺少 data", path)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("解析 GET %s 的 data 失败：%w", path, err)
	}
	return nil
}

// get 发起 GET 请求并返回统一信封中的 data 原文。
func (c apiClient) get(path string) (json.RawMessage, error) {
	request, err := http.NewRequest(http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求 %s 失败：%w", path, err)
	}
	request.Header.Set("Authorization", "Bearer "+c.key)
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求 %s 失败：%w", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 响应失败：%w", path, err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s 返回 %d：%s", path, response.StatusCode, excerpt(payload))
	}
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, fmt.Errorf("解析 %s 响应失败：%w", path, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		return nil, fmt.Errorf("GET %s 返回错误：%s", path, excerpt(envelope.Error))
	}
	return envelope.Data, nil
}

// excerpt 截断过长响应片段，保留可定位的错误上下文。
func excerpt(payload []byte) string {
	const limit = 400
	text := strings.TrimSpace(string(payload))
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}
