package providerplugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"eucli-box/pkg/types"
)

func copyProviderTreeForTest(t *testing.T, source string, target string) {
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

// TestProviderPluginSurvivesDirectoryRelocationAndLegacyCurrent 验证模型供应商插件在整包搬移并改名目录后：
// 1. 导入落盘的 current.json 使用相对路径，整体搬移并删除原目录后可正常发现并拉起执行；
// 2. 旧版写死盘符绝对路径的 current.json 搬移后仍能平滑加载并执行。
func TestProviderPluginSurvivesDirectoryRelocationAndLegacyCurrent(t *testing.T) {
	ctx := context.Background()
	originBase := filepath.Join(t.TempDir(), "origin-box")
	originPrograms := filepath.Join(originBase, "programs", "provider-plugins")
	originData := filepath.Join(originBase, "data", "provider-plugins-data")
	archivePath := buildStubProviderPluginArchive(t, "portable-provider", "0.2.0")

	originSys, err := NewSystem(Config{
		SourceDir:   originPrograms,
		ProgramRoot: originPrograms,
		DataDir:     originData,
		BoxVersion:  "0.1.39",
		Timeout:     5 * time.Second,
		Candidates:  stubCandidateReader{},
		HTTPClient:  http.DefaultClient,
	})
	if err != nil {
		t.Fatalf("NewSystem(origin) error = %v", err)
	}
	defer func() { _ = originSys.Shutdown(context.Background()) }()
	if _, err := originSys.ImportPluginPackage(ctx, archivePath); err != nil {
		t.Fatalf("ImportPluginPackage() error = %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state, stateErr := originSys.PluginInstallState(ctx, "portable-provider")
		if stateErr == nil && state.Status == types.ArtifactStatusActive {
			break
		}
		if stateErr == nil && state.Status == types.ArtifactStatusFailed {
			t.Fatalf("import failed: %+v", state)
		}
		time.Sleep(30 * time.Millisecond)
	}
	// 确认常驻进程已就绪再停机，避免与导入尾部的生命周期恢复竞态。
	if models, err := originSys.ListModels(ctx, "portable-provider", "inst-origin", nil, 5*time.Second); err != nil || len(models) != 2 {
		t.Fatalf("ListModels(origin) = %+v, err = %v", models, err)
	}
	if err := originSys.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(origin) error = %v", err)
	}

	// 检查落盘 current.json 使用相对路径而非绝对路径。
	rawCurrent, err := os.ReadFile(filepath.Join(originPrograms, "portable-provider", "current.json"))
	if err != nil {
		t.Fatalf("read current.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(rawCurrent, &doc); err != nil {
		t.Fatalf("unmarshal current.json: %v", err)
	}
	if got, _ := doc["programDirectory"].(string); got != "versions/0.2.0" {
		t.Fatalf("current.json programDirectory = %q, want %q", got, "versions/0.2.0")
	}

	// 整体搬移至新的嵌套改名目录并彻底删除原目录。
	movedBase := filepath.Join(t.TempDir(), "another-drive", "nested", "renamed-box")
	copyProviderTreeForTest(t, originBase, movedBase)
	if err := os.RemoveAll(originBase); err != nil {
		t.Fatalf("remove origin dir: %v", err)
	}

	movedPrograms := filepath.Join(movedBase, "programs", "provider-plugins")
	movedData := filepath.Join(movedBase, "data", "provider-plugins-data")

	verifyMoved := func(label string) {
		t.Helper()
		movedSys, err := NewSystem(Config{
			SourceDir:   movedPrograms,
			ProgramRoot: movedPrograms,
			DataDir:     movedData,
			BoxVersion:  "0.1.39",
			Timeout:     5 * time.Second,
			Candidates:  stubCandidateReader{},
			HTTPClient:  http.DefaultClient,
		})
		if err != nil {
			t.Fatalf("[%s] NewSystem(moved) error = %v", label, err)
		}
		defer func() { _ = movedSys.Shutdown(context.Background()) }()
		if err := movedSys.Start(ctx); err != nil {
			t.Fatalf("[%s] Start(moved) error = %v", label, err)
		}
		list, err := movedSys.ListPlugins(ctx)
		if err != nil || len(list) != 1 || list[0].ID != "portable-provider" || list[0].Status != types.ProviderPluginStatusActive {
			t.Fatalf("[%s] ListPlugins() = %+v, err = %v", label, list, err)
		}
		models, err := movedSys.ListModels(ctx, "portable-provider", "inst-moved", nil, 5*time.Second)
		if err != nil || len(models) != 2 {
			t.Fatalf("[%s] ListModels() = %+v, err = %v", label, models, err)
		}
	}

	verifyMoved("relocated-relative")

	// 场景 2：旧版写死绝对路径 current.json 搬移后仍能平滑加载并执行。
	legacyCurrent := map[string]any{
		"schemaVersion":    1,
		"artifact":         types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindProviderPlugin, ID: "portable-provider"},
		"version":          "0.2.0",
		"platform":         types.ReleasePlatformWindowsX64,
		"programDirectory": `Z:\old-drive\eucli-box\programs\provider-plugins\portable-provider\versions\0.2.0`,
		"status":           "active",
	}
	legacyPayload, err := json.MarshalIndent(legacyCurrent, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy current: %v", err)
	}
	if err := os.WriteFile(filepath.Join(movedPrograms, "portable-provider", "current.json"), legacyPayload, 0o644); err != nil {
		t.Fatalf("write legacy current: %v", err)
	}
	verifyMoved("relocated-legacy-absolute")
}
