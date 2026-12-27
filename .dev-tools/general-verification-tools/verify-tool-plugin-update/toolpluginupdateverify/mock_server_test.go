//go:build eucli_tool_plugin_update

package toolpluginupdateverify

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"eucli-box/pkg/release"
	"eucli-box/pkg/releasecatalog"
	"eucli-box/pkg/releasecheck"
	"eucli-box/pkg/systemplugin"
	"eucli-box/pkg/types"
)

const boxVersion = "0.1.1"

// longActivitySleep 必须超过业务端默认更新等待超时，才能观察到活动阻止。
const longActivitySleep = 35 * time.Second

// ---------- 候选构造 ----------

type toolPluginUpdateCandidate struct {
	identity      types.ReleaseArtifactIdentity
	version       string
	manifest      types.ReleaseManifest
	manifestJSON  []byte
	archiveBytes  []byte
	incompatible  bool
	brokenArchive bool
	brokenBinary  bool
}

type toolPluginUpdateServer struct {
	t               *testing.T
	server          *httptest.Server
	mu              sync.Mutex
	byKey           map[string]*toolPluginUpdateCandidate
	indexes         map[string][]byte
	archiveRequests map[string]int
}

func newToolPluginUpdateServer(t *testing.T) *toolPluginUpdateServer {
	fixture := &toolPluginUpdateServer{
		t:               t,
		byKey:           map[string]*toolPluginUpdateCandidate{},
		indexes:         map[string][]byte{},
		archiveRequests: map[string]int{},
	}
	fixture.server = httptest.NewServer(http.HandlerFunc(fixture.serveHTTP))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *toolPluginUpdateServer) url() string { return f.server.URL }

func (f *toolPluginUpdateServer) client() *http.Client { return f.server.Client() }

// indexSource 是分类对应的固定官方来源（与 sources.json 一致）。
func indexSource(kind string) (owner string, name string, err error) {
	switch kind {
	case types.ReleaseArtifactKindTool, types.ReleaseArtifactKindPlugin:
		return "eucli-projects", "eucli-box-series-release", nil
	default:
		return "", "", fmt.Errorf("未知发布物类别 %q", kind)
	}
}

func (f *toolPluginUpdateServer) addCandidate(candidate *toolPluginUpdateCandidate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := candidateKey(candidate.identity, candidate.version)
	f.byKey[key] = candidate
	f.rebuildIndexLocked()
}

// rebuildIndexLocked 重建统一版本索引 JSON；必须在持锁下调用。
func (f *toolPluginUpdateServer) rebuildIndexLocked() {
	owner, name, err := indexSource(types.ReleaseArtifactKindTool)
	if err != nil {
		f.t.Fatalf("index source: %v", err)
	}
	now := time.Now().UTC()
	artifacts := make(map[string]*releasecatalog.IndexArtifact)
	for _, candidate := range f.byKey {
		artifactKey := candidate.identity.Kind + ":" + candidate.identity.ID
		artifact := artifacts[artifactKey]
		if artifact == nil {
			artifact = &releasecatalog.IndexArtifact{
				Kind:             candidate.identity.Kind,
				ID:               candidate.identity.ID,
				SourceRepository: candidate.manifest.Source.Repository,
			}
			artifacts[artifactKey] = artifact
		}
		tag, tagErr := releasecatalog.TagName(candidate.identity, candidate.version)
		if tagErr != nil {
			f.t.Fatalf("tag name: %v", tagErr)
		}
		fileName, fileErr := releasecatalog.ArchiveName(candidate.identity, candidate.version)
		if fileErr != nil {
			f.t.Fatalf("archive name: %v", fileErr)
		}
		artifact.Versions = append(artifact.Versions, releasecatalog.IndexVersion{
			Version:        candidate.version,
			PublishedAt:    now,
			SourceRevision: candidate.manifest.Source.Commit,
			Compatibility:  candidate.manifest.Compatibility,
			ReleaseNotes:   "release notes " + candidate.version,
			Packages: []releasecatalog.IndexPackage{{
				Platform:   types.ReleasePlatformWindowsX64,
				ReleaseTag: tag,
				FileName:   fileName,
				SizeBytes:  int64(len(candidate.archiveBytes)),
				SHA256:     release.SHA256(candidate.archiveBytes),
				URL:        fmt.Sprintf("https://github.com/%s/%s/releases/download/%s/%s", owner, name, tag, fileName),
			}},
		})
	}
	sorted := make([]releasecatalog.IndexArtifact, 0, len(artifacts))
	for _, artifact := range artifacts {
		sorted = append(sorted, *artifact)
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Kind != sorted[j].Kind {
			return sorted[i].Kind < sorted[j].Kind
		}
		return sorted[i].ID < sorted[j].ID
	})
	index := releasecatalog.Index{SchemaVersion: releasecatalog.IndexSchemaVersionStatic, UpdatedAt: now, Artifacts: sorted}
	payload, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		f.t.Fatalf("marshal index: %v", err)
	}
	if _, err := releasecatalog.DecodeIndex(payload); err != nil {
		f.t.Fatalf("生成的统一索引无效：%v", err)
	}
	f.indexes[owner+"/"+name] = payload
}

func (f *toolPluginUpdateServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/release-catalog/index.json"):
		// 索引路径：{IndexBase}/{owner}/{name}/{ref}/release-catalog/index.json
		prefix := strings.Trim(strings.TrimSuffix(path, "/release-catalog/index.json"), "/")
		parts := strings.Split(prefix, "/")
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		key := parts[0] + "/" + parts[1]
		f.mu.Lock()
		payload := f.indexes[key]
		f.mu.Unlock()
		if payload == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	case strings.Contains(path, "/releases/download/"):
		// 定向下载：/{owner}/{repo}/releases/download/{tag}/{fileName}
		f.mu.Lock()
		var matched *toolPluginUpdateCandidate
		for _, candidate := range f.byKey {
			if strings.HasSuffix(path, candidate.manifest.Archive.Name) {
				matched = candidate
				break
			}
		}
		if matched != nil {
			f.archiveRequests[candidateKey(matched.identity, matched.version)]++
		}
		f.mu.Unlock()
		if matched == nil {
			http.NotFound(w, r)
			return
		}
		if matched.brokenArchive {
			_, _ = w.Write([]byte("corrupted-archive-bytes"))
			return
		}
		_, _ = w.Write(matched.archiveBytes)
	default:
		http.NotFound(w, r)
	}
}

func (f *toolPluginUpdateServer) archiveRequestCount(identity types.ReleaseArtifactIdentity, version string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.archiveRequests[candidateKey(identity, version)]
}

// latestCandidateFor 返回某发布物的最高版本候选（供组件级验证复用同一隔离来源）。
func (f *toolPluginUpdateServer) latestCandidateFor(identity types.ReleaseArtifactIdentity) *releasecheck.ReleaseCandidate {
	f.mu.Lock()
	defer f.mu.Unlock()
	var best *toolPluginUpdateCandidate
	for key, candidate := range f.byKey {
		parts := strings.SplitN(key, "/", 3)
		if len(parts) != 3 || parts[0] != identity.Kind || parts[1] != identity.ID {
			continue
		}
		if best == nil {
			best = candidate
			continue
		}
		order, err := release.CompareVersions(candidate.version, best.version)
		if err == nil && order > 0 {
			best = candidate
		}
	}
	if best == nil {
		return nil
	}
	tag, tagErr := releasecatalog.TagName(best.identity, best.version)
	if tagErr != nil {
		f.t.Fatalf("tag name: %v", tagErr)
	}
	fileName, fileErr := releasecatalog.ArchiveName(best.identity, best.version)
	if fileErr != nil {
		f.t.Fatalf("archive name: %v", fileErr)
	}
	owner, name, err := indexSource(best.identity.Kind)
	if err != nil {
		f.t.Fatalf("index source: %v", err)
	}
	return &releasecheck.ReleaseCandidate{
		Artifact:         best.identity,
		Version:          best.version,
		SourceRevision:   best.manifest.Source.Commit,
		SourceRepository: best.manifest.Source.Repository,
		DataVersion:      best.manifest.DataVersion,
		Compatibility:    best.manifest.Compatibility,
		ReleaseNotes:     "release notes " + best.version,
		Source: types.ReleaseSourceRef{
			Name:       types.ReleaseSourceOfficialName,
			Kind:       types.ReleaseSourceKindGithub,
			Repository: best.manifest.OfficialSource,
		},
		ArchiveURL: f.server.URL + "/" + owner + "/" + name + "/releases/download/" + tag + "/" + fileName,
		SizeBytes:  best.manifest.Archive.Size,
		SHA256:     best.manifest.Archive.SHA256,
	}
}

func candidateKey(identity types.ReleaseArtifactIdentity, version string) string {
	return identity.Kind + "/" + identity.ID + "/" + version
}

// ---------- 成品构造 ----------

func makeToolCandidate(t *testing.T, server *toolPluginUpdateServer, id string, version string, brokenBinary bool, incompatible bool) {
	makeToolCandidateWithSleep(t, server, id, version, brokenBinary, incompatible, 2*time.Second)
}

// makeToolCandidateWithSleep 构造工具候选；sleepFor 控制 ActionID=sleep 时的真实执行时长。
func makeToolCandidateWithSleep(t *testing.T, server *toolPluginUpdateServer, id string, version string, brokenBinary bool, incompatible bool, sleepFor time.Duration) {
	t.Helper()
	executable := buildProbeTool(t, fmt.Sprintf("tool-sleep-%d", sleepFor/time.Second))
	payload := map[string][]byte{
		filepath.ToSlash(filepath.Join("binary", "windows-amd64", id+".exe")): executable,
	}
	if brokenBinary {
		payload[filepath.ToSlash(filepath.Join("binary", "windows-amd64", id+".exe"))] = []byte("not an executable")
	}
	compatibility := types.EucliBoxCompatibility{MinimumVersion: "0.1.0", MaximumVersionExclusive: "0.2.0"}
	if incompatible {
		compatibility = types.EucliBoxCompatibility{MinimumVersion: "0.2.0", MaximumVersionExclusive: "0.3.0"}
	}
	definition := types.ToolDefinition{
		ID:                    id,
		Name:                  "Demo " + id,
		Description:           "demo tool",
		Version:               version,
		EucliBoxCompatibility: compatibility,
		DefaultInvocationMode: "sync",
		Type:                  "local",
		BodyDirectory:         ".",
		Binaries:              []types.ToolBinary{{GOOS: "windows", GOARCH: "amd64", Path: filepath.ToSlash(filepath.Join("binary", "windows-amd64", id+".exe"))}},
	}
	definitionJSON, err := json.MarshalIndent(definition, "", "  ")
	if err != nil {
		t.Fatalf("marshal definition: %v", err)
	}
	payload["definition.json"] = definitionJSON
	payload["README.md"] = []byte("# " + id + "\n")
	payload["changelog.json"] = []byte("{\"schemaVersion\":1,\"entries\":[{\"version\":\"" + version + "\",\"changes\":[\"测试版本。\"]}]}\n")
	payload = addProductRecord(t, payload, types.ReleaseArtifactKindTool, id, version, &compatibility)
	archiveBytes := zipPayload(t, payload)
	manifest := toolManifest(id, version, archiveBytes, &compatibility)
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	server.addCandidate(&toolPluginUpdateCandidate{
		identity:     types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: id},
		version:      version,
		manifest:     manifest,
		manifestJSON: manifestJSON,
		archiveBytes: archiveBytes,
		brokenBinary: brokenBinary,
		incompatible: incompatible,
	})
}

// makeBrokenToolCandidate 构造四种损坏样例：损坏 ZIP、缺少身份定义、身份定义不一致、越界路径。
// 业务端包核验只认包内定义文件（definition.json），损坏样例必须以它为攻击面。
func makeBrokenToolCandidate(t *testing.T, server *toolPluginUpdateServer, id string, version string, brokenKind string) {
	t.Helper()
	executable := buildProbeTool(t, "tool")
	compatibility := types.EucliBoxCompatibility{MinimumVersion: "0.1.0", MaximumVersionExclusive: "0.2.0"}
	definition := types.ToolDefinition{
		ID:                    id,
		Name:                  "Demo " + id,
		Description:           "demo tool",
		Version:               version,
		EucliBoxCompatibility: compatibility,
		DefaultInvocationMode: "sync",
		Type:                  "local",
		BodyDirectory:         ".",
		Binaries:              []types.ToolBinary{{GOOS: "windows", GOARCH: "amd64", Path: filepath.ToSlash(filepath.Join("binary", "windows-amd64", id+".exe"))}},
	}
	definitionJSON, err := json.MarshalIndent(definition, "", "  ")
	if err != nil {
		t.Fatalf("marshal definition: %v", err)
	}
	payload := map[string][]byte{
		filepath.ToSlash(filepath.Join("binary", "windows-amd64", id+".exe")): executable,
		"definition.json": definitionJSON,
		"README.md":       []byte("# " + id + "\n"),
		"changelog.json":  []byte("{\"schemaVersion\":1,\"entries\":[{\"version\":\"" + version + "\",\"changes\":[\"测试版本。\"]}]}\n"),
	}
	payload = addProductRecord(t, payload, types.ReleaseArtifactKindTool, id, version, &compatibility)
	var archiveBytes []byte
	manifest := types.ReleaseManifest{}
	switch brokenKind {
	case "corrupt-zip":
		full := zipPayload(t, payload)
		files := filesFromZip(full)
		archiveBytes = full[:len(full)/2]
		manifest = toolManifestWithFiles(id, version, archiveBytes, &compatibility, files)
	case "missing-identity":
		delete(payload, "definition.json")
		archiveBytes = zipPayload(t, payload)
		manifest = toolManifest(id, version, archiveBytes, &compatibility)
	case "identity-mismatch":
		mismatched := definition
		mismatched.ID = "other-identity"
		mismatchedJSON, marshalErr := json.MarshalIndent(mismatched, "", "  ")
		if marshalErr != nil {
			t.Fatalf("marshal definition: %v", marshalErr)
		}
		payload["definition.json"] = mismatchedJSON
		archiveBytes = zipPayload(t, payload)
		manifest = toolManifest(id, version, archiveBytes, &compatibility)
	case "path-escape":
		archiveBytes = zipPayloadWithExtra(t, payload, "../evil.txt", []byte("escaped"))
		manifest = toolManifest(id, version, archiveBytes, &compatibility)
	default:
		t.Fatalf("未知损坏样例 %q", brokenKind)
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	server.addCandidate(&toolPluginUpdateCandidate{
		identity:     types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: id},
		version:      version,
		manifest:     manifest,
		manifestJSON: manifestJSON,
		archiveBytes: archiveBytes,
	})
}

// onDemandPluginHosting 是按需插件托管参数：惰性启动、非长驻、限时停机。
func onDemandPluginHosting() types.SystemPluginHosting {
	return types.SystemPluginHosting{Start: types.SystemPluginStartLazy, Resident: false, Restart: types.SystemPluginRestartNever, StopTimeoutMs: 3000}
}

// residentPluginHosting 是常驻插件托管参数：随启动、崩溃重启、限时停机。
func residentPluginHosting() types.SystemPluginHosting {
	return types.SystemPluginHosting{Start: types.SystemPluginStartBoot, Resident: true, Restart: types.SystemPluginRestartOnFailure, StopTimeoutMs: 5000}
}

func makePluginCandidate(t *testing.T, server *toolPluginUpdateServer, id string, version string, hosting types.SystemPluginHosting, brokenBinary bool, incompatible bool) {
	t.Helper()
	executable := buildProbeTool(t, "plugin")
	if brokenBinary {
		executable = []byte("not an executable")
	}
	compatibility := types.EucliBoxCompatibility{MinimumVersion: "0.1.0", MaximumVersionExclusive: "0.2.0"}
	if incompatible {
		compatibility = types.EucliBoxCompatibility{MinimumVersion: "0.2.0", MaximumVersionExclusive: "0.3.0"}
	}
	binaryPath := filepath.ToSlash(filepath.Join("binary", id+".exe"))
	manifest := types.SystemPluginManifest{
		ProtocolVersion:       systemplugin.ProtocolVersion,
		ID:                    id,
		Name:                  "Demo " + id,
		Description:           "demo plugin",
		Version:               version,
		EucliBoxCompatibility: compatibility,
		Hosting:               hosting,
		Binaries:              []types.SystemPluginBinary{{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: binaryPath}},
		Capabilities: []types.SystemPluginCapability{{
			Type:       systemplugin.CapabilityPlaceholderValues,
			Interfaces: []types.SystemPluginPlaceholderInterface{{ID: "value", DefaultName: "demo value", Description: "demo"}},
		}},
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal plugin manifest: %v", err)
	}
	payload := map[string][]byte{
		"manifest.json":  manifestJSON,
		binaryPath:       executable,
		"config.json":    []byte("{}\n"),
		"README.md":      []byte("# " + id + "\n"),
		"changelog.json": []byte("{\"schemaVersion\":1,\"entries\":[{\"version\":\"" + version + "\",\"changes\":[\"测试版本。\"]}]}\n"),
	}
	payload = addProductRecord(t, payload, types.ReleaseArtifactKindPlugin, id, version, &compatibility)
	archiveBytes := zipPayload(t, payload)
	releaseManifest := pluginManifest(id, version, archiveBytes, &compatibility)
	releaseManifestJSON, err := json.Marshal(releaseManifest)
	if err != nil {
		t.Fatalf("marshal release manifest: %v", err)
	}
	server.addCandidate(&toolPluginUpdateCandidate{
		identity:     types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: id},
		version:      version,
		manifest:     releaseManifest,
		manifestJSON: releaseManifestJSON,
		archiveBytes: archiveBytes,
		brokenBinary: brokenBinary,
		incompatible: incompatible,
	})
}

func addProductRecord(t *testing.T, payload map[string][]byte, kind string, id string, version string, compatibility *types.EucliBoxCompatibility) map[string][]byte {
	t.Helper()
	product := types.ReleaseProductRecord{
		SchemaVersion:  release.ReleaseManifestSchemaVersion,
		Artifact:       types.ReleaseArtifactIdentity{Kind: kind, ID: id},
		Version:        version,
		Platform:       types.ReleasePlatformWindowsX64,
		OfficialSource: officialSourceForKind(kind),
		Compatibility:  compatibility,
		Source:         types.ReleaseSourceRecord{Repository: "https://github.com/eucli-projects/eucli-box", Commit: "0123456789abcdef0123456789abcdef01234567", Recorded: true},
	}
	productJSON, err := json.MarshalIndent(product, "", "  ")
	if err != nil {
		t.Fatalf("marshal product: %v", err)
	}
	payload["release-product.json"] = productJSON
	return payload
}

func officialSourceForKind(kind string) string {
	switch kind {
	case types.ReleaseArtifactKindTool, types.ReleaseArtifactKindPlugin:
		return "https://github.com/eucli-projects/eucli-box-series-release"
	default:
		return "https://github.com/eucli-projects/eucli-box"
	}
}

func toolManifest(id string, version string, archiveBytes []byte, compatibility *types.EucliBoxCompatibility) types.ReleaseManifest {
	return toolManifestWithFiles(id, version, archiveBytes, compatibility, filesFromZip(archiveBytes))
}

func toolManifestWithFiles(id string, version string, archiveBytes []byte, compatibility *types.EucliBoxCompatibility, files []types.ReleaseFileRecord) types.ReleaseManifest {
	archiveName := fmt.Sprintf("tool-%s_%s_%s.zip", id, version, types.ReleasePlatformWindowsX64)
	return types.ReleaseManifest{
		SchemaVersion:  release.ReleaseManifestSchemaVersion,
		Artifact:       types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: id},
		Version:        version,
		Platform:       types.ReleasePlatformWindowsX64,
		TagName:        id + "/v" + version,
		OfficialSource: officialSourceForKind(types.ReleaseArtifactKindTool),
		Compatibility:  compatibility,
		Source:         types.ReleaseSourceRecord{Repository: "https://github.com/eucli-projects/eucli-box", Commit: "0123456789abcdef0123456789abcdef01234567", Recorded: true},
		Archive:        types.ReleaseFileRecord{Name: archiveName, Size: int64(len(archiveBytes)), SHA256: release.SHA256(archiveBytes)},
		Files:          files,
	}
}

func pluginManifest(id string, version string, archiveBytes []byte, compatibility *types.EucliBoxCompatibility) types.ReleaseManifest {
	archiveName := fmt.Sprintf("plugin-%s_%s_%s.zip", id, version, types.ReleasePlatformWindowsX64)
	return types.ReleaseManifest{
		SchemaVersion:  release.ReleaseManifestSchemaVersion,
		Artifact:       types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: id},
		Version:        version,
		Platform:       types.ReleasePlatformWindowsX64,
		TagName:        id + "/v" + version,
		OfficialSource: officialSourceForKind(types.ReleaseArtifactKindPlugin),
		Compatibility:  compatibility,
		Source:         types.ReleaseSourceRecord{Repository: "https://github.com/eucli-projects/eucli-box", Commit: "0123456789abcdef0123456789abcdef01234567", Recorded: true},
		Archive:        types.ReleaseFileRecord{Name: archiveName, Size: int64(len(archiveBytes)), SHA256: release.SHA256(archiveBytes)},
		Files:          filesFromZip(archiveBytes),
	}
}

func filesFromZip(archiveBytes []byte) []types.ReleaseFileRecord {
	reader, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		return nil
	}
	records := make([]types.ReleaseFileRecord, 0, len(reader.File))
	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		input, err := entry.Open()
		if err != nil {
			continue
		}
		payload, _ := io.ReadAll(input)
		_ = input.Close()
		records = append(records, types.ReleaseFileRecord{Name: entry.Name, Size: int64(len(payload)), SHA256: release.SHA256(payload)})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Name < records[j].Name })
	return records
}

func zipPayload(t *testing.T, payload map[string][]byte) []byte {
	t.Helper()
	return zipPayloadWithExtra(t, payload, "", nil)
}

func zipPayloadWithExtra(t *testing.T, payload map[string][]byte, extraName string, extraBytes []byte) []byte {
	t.Helper()
	names := make([]string, 0, len(payload)+1)
	for name := range payload {
		names = append(names, name)
	}
	if extraName != "" {
		names = append(names, extraName)
	}
	sort.Strings(names)
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, name := range names {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create zip entry: %v", err)
		}
		content := payload[name]
		if name == extraName {
			content = extraBytes
		}
		if _, err := entry.Write(content); err != nil {
			t.Fatalf("write zip entry: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buffer.Bytes()
}

// buildProbeTool 编译基础交接可用的探测程序。
// tool-sleep-N：ActionID=sleep 时真实执行 N 秒；plugin：系统插件控制通道的新协议桩，
// 取值时检测 sleep-marker.txt 后真实执行 5 秒。
func buildProbeTool(t *testing.T, kind string) []byte {
	t.Helper()
	var source string
	switch {
	case strings.HasPrefix(kind, "tool"):
		sleepSeconds := "2"
		if kind != "tool" {
			sleepSeconds = strings.TrimPrefix(kind, "tool-sleep-")
			if sleepSeconds == "" {
				sleepSeconds = "2"
			}
		}
		source = fmt.Sprintf(`package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"time"
)
%[1]s

type input struct {
	ActionID          string `+"`json:\"actionId\"`"+`
	ToolDataDirectory string `+"`json:\"toolDataDirectory\"`"+`
	RequestKind       string `+"`json:\"requestKind\"`"+`
}

func main() {
	stopControl, err := admitControl()
	if err != nil {
		_, _ = os.Stdout.WriteString(`+"`"+`{"status":"failed","content":"control denied"}`+"`"+`)
		os.Exit(3)
	}
	defer stopControl()
	var in input
	_ = json.NewDecoder(os.Stdin).Decode(&in)
	if in.RequestKind == "migration" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"status":   "success",
			"content":  "unchanged",
			"metadata": map[string]any{"migrationState": "data-unchanged", "from": "1.0.0", "to": "1.0.0"},
		})
		return
	}
	if in.ActionID == "sleep" {
		_ = os.MkdirAll(in.ToolDataDirectory, 0o755)
		_ = os.WriteFile(filepath.Join(in.ToolDataDirectory, "marker.txt"), []byte("running"), 0o644)
		time.Sleep(%s * time.Second)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "success", "content": "ok"})
}
`, probeControlPreamble(), sleepSeconds)
	default:
		source = pluginProbeSource
	}
	dir := t.TempDir()
	sourceFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(sourceFile, []byte(source), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	exe := filepath.Join(dir, "probe.exe")
	cmd := exec.Command("go", "build", "-o", exe, sourceFile)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build probe failed: %v\n%s", err, output)
	}
	payload, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read probe: %v", err)
	}
	return payload
}

// pluginProbeSource 是系统插件控制通道的独立最小实现：握手、取值、心跳与停机。
// 它不依赖业务端代码，用于反向校验控制通道协议。
const pluginProbeSource = `package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type probeMessage struct {
	ProtocolVersion int               ` + "`json:\"protocolVersion\"`" + `
	Type            string            ` + "`json:\"type\"`" + `
	RequestID       string            ` + "`json:\"requestId,omitempty\"`" + `
	Sequence        uint64            ` + "`json:\"sequence,omitempty\"`" + `
	PluginID        string            ` + "`json:\"pluginId,omitempty\"`" + `
	DataDirectory   string            ` + "`json:\"dataDirectory,omitempty\"`" + `
	Capabilities    []probeCapability ` + "`json:\"capabilities,omitempty\"`" + `
	Capability      string            ` + "`json:\"capability,omitempty\"`" + `
	Status          string            ` + "`json:\"status,omitempty\"`" + `
	Values          map[string]string ` + "`json:\"values,omitempty\"`" + `
}

type probeCapability struct {
	Type       string   ` + "`json:\"type\"`" + `
	Interfaces []string ` + "`json:\"interfaces,omitempty\"`" + `
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--data-migration" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "success", "migrationState": "data-unchanged", "from": "1.0.0", "to": "1.0.0"})
		os.Exit(0)
	}
	decoder := json.NewDecoder(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	var hello probeMessage
	if err := decoder.Decode(&hello); err != nil {
		os.Exit(3)
	}
	_ = encoder.Encode(probeMessage{ProtocolVersion: hello.ProtocolVersion, Type: "ready", PluginID: hello.PluginID, Capabilities: []probeCapability{{Type: "placeholder-values", Interfaces: []string{"value"}}}})
	for {
		var incoming probeMessage
		if err := decoder.Decode(&incoming); err != nil {
			return
		}
		switch incoming.Type {
		case "invoke":
			if _, err := os.Stat(filepath.Join(hello.DataDirectory, "sleep-marker.txt")); err == nil {
				time.Sleep(5 * time.Second)
			}
			_ = encoder.Encode(probeMessage{ProtocolVersion: hello.ProtocolVersion, Type: "result", RequestID: incoming.RequestID, Status: "success", Values: map[string]string{"value": "ok"}})
		case "ping":
			_ = encoder.Encode(probeMessage{ProtocolVersion: hello.ProtocolVersion, Type: "pong", Sequence: incoming.Sequence})
		case "stop":
			return
		}
	}
}
`

// probeControlPreamble 是探针程序的控制通道接入片段：解析宿主注入的控制环境后连接、
// 握手并保持心跳；不满足控制环境时不接入，直接返回空停止函数。
func probeControlPreamble() string {
	return `
// ---------- tool control ----------

const toolControlProtocolVersion = 1

type controlMessage struct {
	Version  int    ` + "`json:\"version\"`" + `
	Type     string ` + "`json:\"type\"`" + `
	Token    string ` + "`json:\"token,omitempty\"`" + `
	Sequence uint64 ` + "`json:\"sequence,omitempty\"`" + `
}

func admitControl() (func(), error) {
	address := os.Getenv("EUCLI_TOOL_CONTROL_ADDR")
	token := os.Getenv("EUCLI_TOOL_CONTROL_TOKEN")
	version := os.Getenv("EUCLI_TOOL_CONTROL_VERSION")
	required := os.Getenv("EUCLI_TOOL_CONTROL_REQUIRED") == "1"
	if !required && address == "" && token == "" && version == "" {
		return func() {}, nil
	}
	if address == "" || token == "" || version != "1" {
		return nil, os.ErrInvalid
	}
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return nil, err
	}
	encoder := json.NewEncoder(conn)
	decoder := json.NewDecoder(conn)
	if err := encoder.Encode(controlMessage{Version: toolControlProtocolVersion, Type: "hello", Token: token}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var ready controlMessage
	if err := decoder.Decode(&ready); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if ready.Version != toolControlProtocolVersion || ready.Type != "ready" || ready.Token != token {
		_ = conn.Close()
		return nil, os.ErrInvalid
	}
	go func() {
		for {
			var message controlMessage
			if err := decoder.Decode(&message); err != nil {
				return
			}
			if message.Type != "ping" {
				continue
			}
			if err := encoder.Encode(controlMessage{Version: toolControlProtocolVersion, Type: "pong", Token: token, Sequence: message.Sequence}); err != nil {
				return
			}
		}
	}()
	return func() {
		_ = conn.Close()
	}, nil
}
`
}
