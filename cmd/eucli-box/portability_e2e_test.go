package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"eucli-box/pkg/serviceprofile"
	"eucli-box/pkg/systemplugin"
	"eucli-box/pkg/types"
)

const portabilityStubToolSource = `package main

import (
	"encoding/json"
	"net"
	"os"
	"strings"
)

type req struct {
	RequestKind string ` + "`json:\"requestKind\"`" + `
}

type controlMsg struct {
	Version  int    ` + "`json:\"version\"`" + `
	Type     string ` + "`json:\"type\"`" + `
	Token    string ` + "`json:\"token,omitempty\"`" + `
	Sequence uint64 ` + "`json:\"sequence,omitempty\"`" + `
}

func handshakeControl() func() {
	addr := strings.TrimSpace(os.Getenv("EUCLI_TOOL_CONTROL_ADDR"))
	token := strings.TrimSpace(os.Getenv("EUCLI_TOOL_CONTROL_TOKEN"))
	if addr == "" || token == "" {
		return func() {}
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return func() {}
	}
	enc := json.NewEncoder(conn)
	dec := json.NewDecoder(conn)
	_ = enc.Encode(controlMsg{Version: 1, Type: "hello", Token: token})
	var ready controlMsg
	_ = dec.Decode(&ready)
	go func() {
		for {
			var incoming controlMsg
			if err := dec.Decode(&incoming); err != nil {
				return
			}
			if incoming.Type == "ping" {
				_ = enc.Encode(controlMsg{Version: 1, Type: "pong", Token: token, Sequence: incoming.Sequence})
			}
		}
	}()
	return func() { _ = conn.Close() }
}

func main() {
	closeControl := handshakeControl()
	defer closeControl()
	var in req
	_ = json.NewDecoder(os.Stdin).Decode(&in)
	if in.RequestKind == "migration" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"status":   "success",
			"content":  "migrated",
			"metadata": map[string]any{"migrationState": "data-unchanged", "from": "1.0.0", "to": "1.0.0"},
		})
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "success", "content": "portable-tool-ok"})
}
`

const portabilityStubProviderSource = `package main

import (
	"encoding/json"
	"fmt"
	"os"
)

type msg struct {
	ProtocolVersion int            ` + "`json:\"protocolVersion\"`" + `
	Type            string         ` + "`json:\"type\"`" + `
	RequestID       string         ` + "`json:\"requestId,omitempty\"`" + `
	Sequence        uint64         ` + "`json:\"sequence,omitempty\"`" + `
	PluginID        string         ` + "`json:\"pluginId,omitempty\"`" + `
	Status          string         ` + "`json:\"status,omitempty\"`" + `
	Models          []map[string]any ` + "`json:\"models,omitempty\"`" + `
}

func main() {
	if len(os.Args) >= 3 && os.Args[1] == "--data-migration" {
		_ = os.MkdirAll(os.Args[2], 0o755)
		_, _ = fmt.Fprintln(os.Stdout, ` + "`{\"status\":\"success\",\"migrationState\":\"data-unchanged\"}`" + `)
		return
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		var req msg
		if err := dec.Decode(&req); err != nil {
			return
		}
		switch req.Type {
		case "hello":
			_ = enc.Encode(msg{ProtocolVersion: 1, Type: "ready", PluginID: req.PluginID})
		case "ping":
			_ = enc.Encode(msg{ProtocolVersion: 1, Type: "pong", Sequence: req.Sequence})
		case "stop":
			return
		case "list_models":
			_ = enc.Encode(msg{
				ProtocolVersion: 1,
				Type:            "models_result",
				RequestID:       req.RequestID,
				Status:          "success",
				Models: []map[string]any{
					{"id": "portable-model", "name": "Portable Model", "protocol": "openai"},
				},
			})
		}
	}
}
`

const portabilityStubSystemPluginSource = `package main

import (
	"encoding/json"
	"fmt"
	"os"
)

type capability struct {
	Type       string   ` + "`json:\"type\"`" + `
	Interfaces []string ` + "`json:\"interfaces,omitempty\"`" + `
}

type msg struct {
	ProtocolVersion int               ` + "`json:\"protocolVersion\"`" + `
	Type            string            ` + "`json:\"type\"`" + `
	RequestID       string            ` + "`json:\"requestId,omitempty\"`" + `
	Sequence        uint64            ` + "`json:\"sequence,omitempty\"`" + `
	PluginID        string            ` + "`json:\"pluginId,omitempty\"`" + `
	Capabilities    []capability      ` + "`json:\"capabilities,omitempty\"`" + `
	Status          string            ` + "`json:\"status,omitempty\"`" + `
	Values          map[string]string ` + "`json:\"values,omitempty\"`" + `
}

func main() {
	if len(os.Args) >= 3 && os.Args[1] == "--data-migration" {
		_ = os.MkdirAll(os.Args[2], 0o755)
		_, _ = fmt.Fprintln(os.Stdout, ` + "`{\"status\":\"success\",\"migrationState\":\"data-unchanged\",\"from\":\"1.0.0\",\"to\":\"1.0.0\"}`" + `)
		return
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		var req msg
		if err := dec.Decode(&req); err != nil {
			return
		}
		switch req.Type {
		case "hello":
			_ = enc.Encode(msg{
				ProtocolVersion: req.ProtocolVersion,
				Type:            "ready",
				PluginID:        req.PluginID,
				Capabilities:    []capability{{Type: "placeholder-values", Interfaces: []string{"value"}}},
			})
		case "ping":
			_ = enc.Encode(msg{ProtocolVersion: req.ProtocolVersion, Type: "pong", Sequence: req.Sequence})
		case "stop":
			return
		case "invoke":
			_ = enc.Encode(msg{
				ProtocolVersion: req.ProtocolVersion,
				Type:            "result",
				RequestID:       req.RequestID,
				Status:          "success",
				Values:          map[string]string{"value": "portable-sys-ok"},
			})
		}
	}
}
`

type runningBoxInstance struct {
	t        *testing.T
	dir      string
	cmd      *exec.Cmd
	endpoint string
	key      string
	client   *http.Client
	logMu    sync.Mutex
	logs     bytes.Buffer
	waitDone chan error
}

func (b *runningBoxInstance) stop() {
	b.t.Helper()
	if b.cmd == nil || b.cmd.Process == nil {
		return
	}
	if err := b.cmd.Process.Signal(os.Interrupt); err == nil {
		select {
		case <-b.waitDone:
			b.cmd = nil
			return
		case <-time.After(8 * time.Second):
		}
	}
	_ = b.cmd.Process.Kill()
	<-b.waitDone
	b.cmd = nil
}

func removeDirAfterProcessExit(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.RemoveAll(dir)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("remove dir %s: %v", dir, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (b *runningBoxInstance) logText() string {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	return b.logs.String()
}

func (b *runningBoxInstance) callRaw(method string, path string, body []byte, contentType string) (int, []byte) {
	b.t.Helper()
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, b.endpoint+path, reader)
	if err != nil {
		b.t.Fatalf("NewRequest(%s %s): %v", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+b.key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("HTTP %s %s failed: %v\nlogs:\n%s", method, path, err, b.logText())
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("read response %s %s: %v", method, path, err)
	}
	return resp.StatusCode, payload
}

func (b *runningBoxInstance) callJSON(method string, path string, body string) (int, map[string]any) {
	b.t.Helper()
	status, raw := b.callRaw(method, path, []byte(body), "application/json")
	var envelope map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &envelope)
	}
	return status, envelope
}

func startPortableBox(t *testing.T, boxDir string) *runningBoxInstance {
	t.Helper()
	exeName := "eucli-box"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	exePath := filepath.Join(boxDir, exeName)
	cmd := exec.Command(exePath, "-port", "0")
	cmd.Dir = boxDir
	cmd.Env = append(os.Environ(),
		"EUCLI_BOX_SECRET_KEY_PATH="+filepath.Join(boxDir, "data", "secret.key"),
	)
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = cmd.Stdout

	inst := &runningBoxInstance{
		t:        t,
		dir:      boxDir,
		cmd:      cmd,
		client:   &http.Client{Timeout: 15 * time.Second},
		waitDone: make(chan error, 1),
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start eucli-box in %s: %v", boxDir, err)
	}

	readyCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdoutPipe)
		for scanner.Scan() {
			line := scanner.Text()
			inst.logMu.Lock()
			inst.logs.WriteString(line)
			inst.logs.WriteByte('\n')
			inst.logMu.Unlock()
			const marker = "listening on "
			if idx := strings.Index(line, marker); idx >= 0 && strings.Contains(line, "is ready") {
				rest := strings.TrimSpace(line[idx+len(marker):])
				if fields := strings.Fields(rest); len(fields) > 0 {
					select {
					case readyCh <- fields[0]:
					default:
					}
				}
			}
		}
	}()
	go func() {
		inst.waitDone <- cmd.Wait()
	}()

	select {
	case endpoint := <-readyCh:
		inst.endpoint = endpoint
	case waitErr := <-inst.waitDone:
		t.Fatalf("eucli-box exited before ready: %v\nlogs:\n%s", waitErr, inst.logText())
	case <-time.After(30 * time.Second):
		inst.stop()
		t.Fatalf("timed out waiting for eucli-box ready\nlogs:\n%s", inst.logText())
	}

	profile, err := serviceprofile.Load(filepath.Join(boxDir, "data"))
	if err != nil {
		inst.stop()
		t.Fatalf("load service-profile.json: %v\nlogs:\n%s", err, inst.logText())
	}
	inst.key = profile.Key
	return inst
}

func buildGoBinary(t *testing.T, source string, outputPath string) {
	t.Helper()
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcFile, []byte(source), 0o644); err != nil {
		t.Fatalf("write stub source: %v", err)
	}
	cmd := exec.Command("go", "build", "-o", outputPath, srcFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", outputPath, err, string(out))
	}
}

func zipDirToBytes(t *testing.T, root string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	})
	if err != nil {
		t.Fatalf("zip dir: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func buildPortableToolArchive(t *testing.T, id string, version string) []byte {
	t.Helper()
	stage := t.TempDir()
	binName := id
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	relBin := "binary/" + binName
	binPath := filepath.Join(stage, filepath.FromSlash(relBin))
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatalf("mkdir tool bin: %v", err)
	}
	buildGoBinary(t, portabilityStubToolSource, binPath)
	def := types.ToolDefinition{
		ID:                    id,
		Name:                  "Portable " + id,
		Description:           "portable test tool",
		Version:               version,
		EucliBoxCompatibility: types.EucliBoxCompatibility{MinimumVersion: "0.1.0", MaximumVersionExclusive: "1.0.0"},
		DefaultInvocationMode: types.ToolInvocationModeSync,
		Type:                  "local",
		BodyDirectory:         ".",
		Binaries:              []types.ToolBinary{{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: relBin}},
	}
	payload, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		t.Fatalf("marshal tool def: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "definition.json"), payload, 0o644); err != nil {
		t.Fatalf("write definition.json: %v", err)
	}
	return zipDirToBytes(t, stage)
}

func buildPortableProviderArchive(t *testing.T, id string, version string) []byte {
	t.Helper()
	stage := t.TempDir()
	binName := id
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	relBin := "bin/" + binName
	binPath := filepath.Join(stage, filepath.FromSlash(relBin))
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatalf("mkdir provider bin: %v", err)
	}
	buildGoBinary(t, portabilityStubProviderSource, binPath)
	manifest := types.ProviderPluginManifest{
		ProtocolVersion: 1,
		ID:              id,
		Name:            "Portable " + id,
		Description:     "portable test provider plugin",
		Version:         version,
		EucliBoxCompatibility: types.EucliBoxCompatibility{
			MinimumVersion:          "0.1.0",
			MaximumVersionExclusive: "1.0.0",
		},
		Hosting: types.ProviderPluginHosting{
			Start:         types.ProviderPluginStartBoot,
			Resident:      true,
			Restart:       types.ProviderPluginRestartOnFailure,
			StopTimeoutMs: 2000,
		},
		Binaries:        []types.ProviderPluginBinary{{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: relBin}},
		DefaultProtocol: types.ProviderProtocolOpenAI,
		AuthMethods:     []types.ProviderPluginAuthMethod{{ID: "manual", Type: types.ProviderPluginAuthTypeManual, Label: "Manual"}},
	}
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal provider manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), payload, 0o644); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	return zipDirToBytes(t, stage)
}

func buildPortableSystemPluginArchive(t *testing.T, id string, version string) []byte {
	t.Helper()
	stage := t.TempDir()
	binName := id
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	relBin := "bin/" + binName
	binPath := filepath.Join(stage, filepath.FromSlash(relBin))
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatalf("mkdir system plugin bin: %v", err)
	}
	buildGoBinary(t, portabilityStubSystemPluginSource, binPath)
	manifest := types.SystemPluginManifest{
		ProtocolVersion: systemplugin.ProtocolVersion,
		ID:              id,
		Name:            "Portable " + id,
		Description:     "portable test system plugin",
		Version:         version,
		EucliBoxCompatibility: types.EucliBoxCompatibility{
			MinimumVersion:          "0.1.0",
			MaximumVersionExclusive: "1.0.0",
		},
		Hosting: types.SystemPluginHosting{
			Start:         types.SystemPluginStartLazy,
			Resident:      false,
			Restart:       types.SystemPluginRestartNever,
			StopTimeoutMs: 2000,
		},
		Binaries: []types.SystemPluginBinary{{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: relBin}},
		Capabilities: []types.SystemPluginCapability{{
			Type:       systemplugin.CapabilityPlaceholderValues,
			Interfaces: []types.SystemPluginPlaceholderInterface{{ID: "value", DefaultName: "portable value", Description: "portable"}},
		}},
	}
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal system plugin manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), payload, 0o644); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	return zipDirToBytes(t, stage)
}

func copyPortableDirectory(t *testing.T, source string, target string) {
	t.Helper()
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		info, err := entry.Info()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		t.Fatalf("copy directory %s -> %s: %v", source, target, err)
	}
}

func waitHTTPArtifactActive(t *testing.T, box *runningBoxInstance, statePath string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		status, env := box.callJSON(http.MethodGet, statePath, "")
		if status == http.StatusOK {
			data, _ := env["data"].(map[string]any)
			if data["status"] == types.ArtifactStatusActive {
				return
			}
			if data["status"] == types.ArtifactStatusFailed || data["status"] == types.ArtifactStatusBlocked {
				t.Fatalf("artifact %s failed: %#v", statePath, data)
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to become active", statePath)
}

func assertCurrentRecordRelativeOnDisk(t *testing.T, currentPath string, wantVersion string) {
	t.Helper()
	payload, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatalf("read %s: %v", currentPath, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", currentPath, err)
	}
	wantRel := "versions/" + wantVersion
	if got, _ := doc["programDirectory"].(string); got != wantRel {
		t.Fatalf("%s programDirectory = %q, want %q (raw=%s)", currentPath, got, wantRel, string(payload))
	}
	if sv, _ := doc["schemaVersion"].(float64); int(sv) != 2 {
		t.Fatalf("%s schemaVersion = %v, want 2 (raw=%s)", currentPath, doc["schemaVersion"], string(payload))
	}
}

// TestEucliBoxPortableRelocationEndToEnd 编译真实 eucli-box 二进制与三类真实桩产物，
// 全链路验证：
//  1. 首次安装 AI 工具、供应商插件、系统插件后，落盘 current.json 均使用相对路径；
//  2. 整体搬移并改名 eucli-box 目录、彻底删除原目录后重启，三类产物全部正常加载并可执行；
//  3. 将三类 current.json 改为旧版写死盘符绝对路径（含异盘路径）并混入一个损坏的兄弟目录后重启，
//     启动阶段自动平滑迁移三份合法记录为相对格式且不阻断启动，三类产物全部正常加载与执行。
func TestEucliBoxPortableRelocationEndToEnd(t *testing.T) {
	originDir := filepath.Join(t.TempDir(), "origin-box")
	if err := os.MkdirAll(originDir, 0o755); err != nil {
		t.Fatalf("mkdir origin box: %v", err)
	}
	exeName := "eucli-box"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	buildCmd := exec.Command("go", "build", "-o", filepath.Join(originDir, exeName), ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build eucli-box: %v\n%s", err, string(out))
	}

	toolZip := buildPortableToolArchive(t, "portable-tool", "0.1.0")
	providerZip := buildPortableProviderArchive(t, "portable-provider", "0.1.0")
	sysPluginZip := buildPortableSystemPluginArchive(t, "portable-sys", "0.1.0")

	// 阶段 1：在原始位置启动 eucli-box 并安装三类产物。
	originBox := startPortableBox(t, originDir)
	defer originBox.stop()

	for _, item := range []struct {
		importPath string
		statePath  string
		payload    []byte
	}{
		{"/api/tools/import", "/api/tools/portable-tool/install-state", toolZip},
		{"/api/provider-plugins/import", "/api/provider-plugins/portable-provider/install-state", providerZip},
		{"/api/system-plugins/import", "/api/system-plugins/portable-sys/install-state", sysPluginZip},
	} {
		status, body := originBox.callRaw(http.MethodPost, item.importPath, item.payload, "application/zip")
		if status != http.StatusOK {
			t.Fatalf("POST %s HTTP %d: %s", item.importPath, status, string(body))
		}
		waitHTTPArtifactActive(t, originBox, item.statePath)
	}

	// 在原始位置预先创建插件供应商与系统插件占位符，验证数据区同样随目录便携迁移。
	status, provResp := originBox.callJSON(http.MethodPost, "/api/providers", `{"id":"prov-portable","name":"Portable Plugin Provider","connectionMode":"provider_plugin","pluginId":"portable-provider"}`)
	if status < 200 || status >= 300 {
		t.Fatalf("POST /api/providers HTTP %d: %#v", status, provResp)
	}
	status, phResp := originBox.callJSON(http.MethodPost, "/api/placeholders/plugin-interfaces", `{"pluginId":"portable-sys","interfaceId":"value"}`)
	if status < 200 || status >= 300 {
		t.Fatalf("POST /api/placeholders/plugin-interfaces HTTP %d: %#v", status, phResp)
	}

	originBox.stop()

	// 校验三份落盘 current.json 均已持久化为相对路径格式。
	assertCurrentRecordRelativeOnDisk(t, filepath.Join(originDir, "programs", "ai-tools", "portable-tool", "current.json"), "0.1.0")
	assertCurrentRecordRelativeOnDisk(t, filepath.Join(originDir, "programs", "provider-plugins", "portable-provider", "current.json"), "0.1.0")
	assertCurrentRecordRelativeOnDisk(t, filepath.Join(originDir, "programs", "system-plugins", "portable-sys", "current.json"), "0.1.0")

	// 阶段 2：将整个 eucli-box 文件夹搬移到更深外层层级并改名，彻底删除原始目录。
	relocatedDir := filepath.Join(t.TempDir(), "other-drive", "deep-layer", "renamed-eucli-box")
	copyPortableDirectory(t, originDir, relocatedDir)
	removeDirAfterProcessExit(t, originDir)

	verifyAllLive := func(label string, box *runningBoxInstance) {
		t.Helper()
		// 1. AI 工具已装且活跃。
		st, env := box.callJSON(http.MethodGet, "/api/tools/portable-tool/install-state", "")
		data, _ := env["data"].(map[string]any)
		if st != http.StatusOK || data["status"] != types.ArtifactStatusActive || data["currentVersion"] != "0.1.0" {
			t.Fatalf("[%s] tool install-state HTTP %d: %#v", label, st, env)
		}
		st, env = box.callJSON(http.MethodGet, "/api/tools/portable-tool", "")
		if st != http.StatusOK {
			t.Fatalf("[%s] GET /api/tools/portable-tool HTTP %d: %#v", label, st, env)
		}

		// 2. 供应商插件已装、活跃，且能真实拉起插件进程刷新模型。
		st, env = box.callJSON(http.MethodGet, "/api/provider-plugins/portable-provider/install-state", "")
		data, _ = env["data"].(map[string]any)
		if st != http.StatusOK || data["status"] != types.ArtifactStatusActive || data["currentVersion"] != "0.1.0" {
			t.Fatalf("[%s] provider-plugin install-state HTTP %d: %#v", label, st, env)
		}
		st, env = box.callJSON(http.MethodPost, "/api/providers/prov-portable/models/refresh", "{}")
		if st != http.StatusOK {
			t.Fatalf("[%s] refresh plugin provider models HTTP %d: %#v", label, st, env)
		}
		if raw, _ := json.Marshal(env); !strings.Contains(string(raw), "portable-model") {
			t.Fatalf("[%s] refreshed models missing portable-model: %s", label, string(raw))
		}

		// 3. 系统插件已装、活跃，且能真实拉起插件进程解析占位符。
		st, env = box.callJSON(http.MethodGet, "/api/system-plugins/portable-sys/install-state", "")
		data, _ = env["data"].(map[string]any)
		if st != http.StatusOK || data["status"] != types.ArtifactStatusActive || data["currentVersion"] != "0.1.0" {
			t.Fatalf("[%s] system-plugin install-state HTTP %d: %#v", label, st, env)
		}
		st, env = box.callJSON(http.MethodPost, "/api/placeholders/preview", `{"text":"{{portable value}}"}`)
		if st != http.StatusOK {
			t.Fatalf("[%s] placeholder preview HTTP %d: %#v", label, st, env)
		}
		previewData, _ := env["data"].(map[string]any)
		if rendered, _ := previewData["text"].(string); rendered != "portable-sys-ok" {
			t.Fatalf("[%s] placeholder preview text = %q, want %q (env=%#v)", label, rendered, "portable-sys-ok", env)
		}
	}

	relocatedBox := startPortableBox(t, relocatedDir)
	defer relocatedBox.stop()
	verifyAllLive("relocated-relative", relocatedBox)
	relocatedBox.stop()

	// 阶段 3：把三份 current.json 改写为旧版写死盘符绝对路径（模拟老版本用户搬移后升级启动），
	// 并额外放置一个损坏的兄弟目录 current.json 验证不阻断启动也不覆盖损坏现场。
	legacyTargets := []struct {
		kind    string
		id      string
		path    string
		oldPath string
	}{
		{
			kind:    types.ReleaseArtifactKindTool,
			id:      "portable-tool",
			path:    filepath.Join(relocatedDir, "programs", "ai-tools", "portable-tool", "current.json"),
			oldPath: `Z:\legacy-drive\old-eucli-box\programs\ai-tools\portable-tool\versions\0.1.0`,
		},
		{
			kind:    types.ReleaseArtifactKindProviderPlugin,
			id:      "portable-provider",
			path:    filepath.Join(relocatedDir, "programs", "provider-plugins", "portable-provider", "current.json"),
			oldPath: `Z:\legacy-drive\old-eucli-box\programs\provider-plugins\portable-provider\versions\0.1.0`,
		},
		{
			kind:    types.ReleaseArtifactKindPlugin,
			id:      "portable-sys",
			path:    filepath.Join(relocatedDir, "programs", "system-plugins", "portable-sys", "current.json"),
			oldPath: `Z:\legacy-drive\old-eucli-box\programs\system-plugins\portable-sys\versions\0.1.0`,
		},
	}
	for _, target := range legacyTargets {
		legacyDoc := map[string]any{
			"schemaVersion":    1,
			"artifact":         types.ReleaseArtifactIdentity{Kind: target.kind, ID: target.id},
			"version":          "0.1.0",
			"platform":         types.ReleasePlatformWindowsX64,
			"programDirectory": target.oldPath,
			"status":           "active",
		}
		raw, err := json.MarshalIndent(legacyDoc, "", "  ")
		if err != nil {
			t.Fatalf("marshal legacy doc: %v", err)
		}
		if err := os.WriteFile(target.path, raw, 0o644); err != nil {
			t.Fatalf("write legacy %s: %v", target.path, err)
		}
	}
	brokenCurrentPath := filepath.Join(relocatedDir, "programs", "ai-tools", "corrupted-sibling", "current.json")
	if err := os.MkdirAll(filepath.Dir(brokenCurrentPath), 0o755); err != nil {
		t.Fatalf("mkdir broken sibling: %v", err)
	}
	if err := os.WriteFile(brokenCurrentPath, []byte(`{"broken":true}`), 0o644); err != nil {
		t.Fatalf("write broken sibling: %v", err)
	}

	migratedBox := startPortableBox(t, relocatedDir)
	defer migratedBox.stop()
	verifyAllLive("relocated-legacy-auto-migrated", migratedBox)
	migratedBox.stop()

	// 核验启动阶段已自动把三份旧版 current.json 升级写回为相对定位格式，且损坏兄弟文件保持原样。
	for _, target := range legacyTargets {
		assertCurrentRecordRelativeOnDisk(t, target.path, "0.1.0")
	}
	brokenRaw, err := os.ReadFile(brokenCurrentPath)
	if err != nil || string(brokenRaw) != `{"broken":true}` {
		t.Fatalf("broken sibling current.json altered: raw=%q err=%v", string(brokenRaw), err)
	}
}
