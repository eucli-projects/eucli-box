package systemplugin

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

func copySystemPluginTreeForTest(t *testing.T, source string, target string) {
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
		t.Fatalf("copy tree %s -> %s: %v", source, target, err)
	}
}

// TestSystemPluginSurvivesDirectoryRelocationAndLegacyCurrent 验证系统插件在整包搬移并改名目录后：
// 1. 安装落盘的 current.json 使用相对路径，整体搬移并删除原目录后可正常加载与执行；
// 2. 旧版写死盘符绝对路径的 current.json 搬移后仍能平滑加载并解析占位符。
func TestSystemPluginSurvivesDirectoryRelocationAndLegacyCurrent(t *testing.T) {
	ctx := context.Background()
	fixture := newPluginOperationFixture(t)
	fixture.makePluginCandidate("portable-sys", "0.1.0", onDemandHosting(), false, map[string]any{"values": map[string]string{"value": "moved-ok"}})
	state := fixture.installPluginAndWait(t, "portable-sys")
	if state.Status != types.ArtifactStatusActive || state.CurrentVersion != "0.1.0" {
		t.Fatalf("install state = %#v", state)
	}
	if _, err := fixture.system.SavePluginUserConfig(ctx, "portable-sys", types.SystemPluginUserConfig{
		UserConfig:               map[string]any{"region": "utc"},
		PlaceholderNameOverrides: map[string]string{"value": "custom moved value"},
	}); err != nil {
		t.Fatalf("SavePluginUserConfig() error = %v", err)
	}
	if err := fixture.system.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(origin) error = %v", err)
	}

	// 检查落盘 current.json 使用相对路径而非绝对路径。
	rawCurrent, err := os.ReadFile(filepath.Join(fixture.sourceDir, "portable-sys", "current.json"))
	if err != nil {
		t.Fatalf("read current.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(rawCurrent, &doc); err != nil {
		t.Fatalf("unmarshal current.json: %v", err)
	}
	if got, _ := doc["programDirectory"].(string); got != "versions/0.1.0" {
		t.Fatalf("current.json programDirectory = %q, want %q", got, "versions/0.1.0")
	}

	// 整体搬移程序区与数据区到新的嵌套改名目录，并删除原程序目录。
	movedBase := filepath.Join(t.TempDir(), "other-drive", "deep", "renamed-box")
	movedProgramRoot := filepath.Join(movedBase, "programs")
	movedSourceDir := filepath.Join(movedProgramRoot, "system-plugins")
	movedDataDir := filepath.Join(movedBase, "data", "system-plugins")
	copySystemPluginTreeForTest(t, fixture.programRoot, movedProgramRoot)
	copySystemPluginTreeForTest(t, filepath.Join(fixture.dataRoot, "system-plugins"), movedDataDir)
	if err := os.RemoveAll(fixture.programRoot); err != nil {
		t.Fatalf("remove origin program root: %v", err)
	}

	verifyMoved := func(label string) {
		t.Helper()
		movedSys, err := NewSystem(Config{
			SourceDir:   movedSourceDir,
			DataDir:     movedDataDir,
			Timeout:     10 * time.Second,
			BoxVersion:  "0.1.0",
			ProgramRoot: movedProgramRoot,
			Candidates:  fixture.candidates,
			HTTPClient:  fixture.server.Client(),
		})
		if err != nil {
			t.Fatalf("[%s] NewSystem(moved) error = %v", label, err)
		}
		defer func() { _ = movedSys.Shutdown(context.Background()) }()
		if err := movedSys.Start(ctx); err != nil {
			t.Fatalf("[%s] Start(moved) error = %v", label, err)
		}
		plugins, err := movedSys.ListPlugins(ctx)
		if err != nil || len(plugins) != 1 || plugins[0].ID != "portable-sys" || plugins[0].Status != types.SystemPluginStatusActive {
			t.Fatalf("[%s] ListPlugins() = %+v, err = %v", label, plugins, err)
		}
		view, err := movedSys.LoadPlugin(ctx, "portable-sys")
		if err != nil || view.UserConfig["region"] != "utc" {
			t.Fatalf("[%s] LoadPlugin() userConfig = %+v, err = %v", label, view.UserConfig, err)
		}
		values, problems := movedSys.ResolvePlaceholderValues(ctx, []types.SystemPluginPlaceholderSource{testSource("portable-sys", "value", "custom moved value")})
		if len(problems) != 0 || len(values) != 1 || values[0].Value != "moved-ok" {
			t.Fatalf("[%s] ResolvePlaceholderValues() values=%+v problems=%+v", label, values, problems)
		}
	}

	verifyMoved("relocated-relative")

	// 场景 2：旧版写死绝对路径 current.json 搬移后仍能平滑加载并解析占位符。
	legacyCurrent := map[string]any{
		"schemaVersion":    1,
		"artifact":         types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: "portable-sys"},
		"version":          "0.1.0",
		"platform":         types.ReleasePlatformWindowsX64,
		"programDirectory": `Z:\old-drive\eucli-box\programs\system-plugins\portable-sys\versions\0.1.0`,
		"status":           "active",
	}
	legacyPayload, err := json.MarshalIndent(legacyCurrent, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy current: %v", err)
	}
	if err := os.WriteFile(filepath.Join(movedSourceDir, "portable-sys", "current.json"), legacyPayload, 0o644); err != nil {
		t.Fatalf("write legacy current: %v", err)
	}
	verifyMoved("relocated-legacy-absolute")
}
