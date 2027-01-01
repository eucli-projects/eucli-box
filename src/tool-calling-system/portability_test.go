package toolcalling

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eucli-box/pkg/release"
	"eucli-box/pkg/releasecheck"
	"eucli-box/pkg/types"
	datastorage "eucli-box/src/data-storage-system"
)

func copyTreeForPortabilityTest(t *testing.T, source string, target string) {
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

func newRelocatedToolSystem(t *testing.T, programRoot string, dataRoot string) System {
	t.Helper()
	storage, err := datastorage.NewSystem(datastorage.Config{RootDir: dataRoot, ToolBodiesRoot: programRoot})
	if err != nil {
		t.Fatalf("datastorage.NewSystem() error = %v", err)
	}
	if err := storage.Initialize(context.Background()); err != nil {
		t.Fatalf("storage.Initialize() error = %v", err)
	}
	sys, err := NewSystem(Config{
		BoxVersion:  "0.1.0",
		ProgramRoot: programRoot,
		DataRoot:    dataRoot,
		Candidates:  &fakeCandidateReader{candidates: map[string]*releasecheck.ReleaseCandidate{}},
		HTTPClient:  http.DefaultClient,
	}, &fakePermission{}, storage)
	if err != nil {
		t.Fatalf("NewSystem() error = %v", err)
	}
	t.Cleanup(func() { _ = sys.Shutdown(context.Background()) })
	return sys
}

// TestManagedToolSurvivesDirectoryRelocationAndLegacyCurrent 验证 AI 工具在整包搬移并改名目录后：
// 1. 新安装生成的 current.json 持久化为相对路径，搬移并删除旧目录后可正常加载与执行；
// 2. 旧版写死盘符绝对路径的 current.json 搬移后仍可平滑加载并执行。
func TestManagedToolSurvivesDirectoryRelocationAndLegacyCurrent(t *testing.T) {
	ctx := context.Background()
	originBase := filepath.Join(t.TempDir(), "origin-box")
	originData := filepath.Join(originBase, "data")
	originPrograms := filepath.Join(originBase, "programs", "ai-tools")
	now := time.Now().UTC()
	if err := datastorage.WriteStorageVersion(ctx, originData, datastorage.StorageVersion{Version: "1.4.0", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("WriteStorageVersion() error = %v", err)
	}

	originSys := newRelocatedToolSystem(t, originPrograms, originData)
	contentDir := buildImportToolContents(t, "portable-tool", "0.1.0", "0.1.0", "0.2.0")
	if _, err := originSys.ImportToolPackage(ctx, writeImportArchive(t, contentDir)); err != nil {
		t.Fatalf("ImportToolPackage() error = %v", err)
	}
	final := waitSystemToolTerminal(t, originSys, "portable-tool")
	if final.Status != types.ArtifactStatusActive || final.CurrentVersion != "0.1.0" {
		t.Fatalf("install final state = %#v", final)
	}
	if err := originSys.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(origin) error = %v", err)
	}

	// 检查落盘 current.json 不含本机绝对路径。
	rawCurrent, err := os.ReadFile(filepath.Join(originPrograms, "portable-tool", "current.json"))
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

	// 整体搬移到新的多层改名目录并彻底删除旧目录。
	movedBase := filepath.Join(t.TempDir(), "other-volume", "nested", "renamed-eucli-box")
	copyTreeForPortabilityTest(t, originBase, movedBase)
	if err := os.RemoveAll(originBase); err != nil {
		t.Fatalf("remove origin dir: %v", err)
	}

	movedPrograms := filepath.Join(movedBase, "programs", "ai-tools")
	movedData := filepath.Join(movedBase, "data")
	movedSys := newRelocatedToolSystem(t, movedPrograms, movedData)

	assertToolActiveAndRunnable := func(label string, sys System) {
		t.Helper()
		state, err := sys.ToolInstallState(ctx, "portable-tool")
		if err != nil {
			t.Fatalf("[%s] ToolInstallState() error = %v", label, err)
		}
		if state.Status != types.ArtifactStatusActive || !state.Installed || state.CurrentVersion != "0.1.0" {
			t.Fatalf("[%s] state = %#v", label, state)
		}
		tool, err := sys.LoadTool(ctx, "portable-tool")
		if err != nil {
			t.Fatalf("[%s] LoadTool() error = %v", label, err)
		}
		if !strings.HasPrefix(filepath.Clean(tool.BodyDirectory), filepath.Clean(movedPrograms)) {
			t.Fatalf("[%s] tool.BodyDirectory = %q, expected under %q", label, tool.BodyDirectory, movedPrograms)
		}
		plan := allowedPlan(tool, "")
		executable, err := selectExecutable(tool)
		if err != nil {
			t.Fatalf("[%s] selectExecutable() error = %v", label, err)
		}
		plan.Executable = executable
		result, err := sys.Execute(ctx, plan)
		if err != nil {
			t.Fatalf("[%s] Execute() error = %v", label, err)
		}
		if result.Status != types.ToolStatusSuccess || result.Content != "ok" {
			t.Fatalf("[%s] Execute() result = %#v", label, result)
		}
	}

	assertToolActiveAndRunnable("relocated-relative", movedSys)

	// 场景 2：模拟旧版本写死的盘符绝对路径 current.json 搬移后直接读取。
	legacyCurrent := map[string]any{
		"schemaVersion":    1,
		"artifact":         types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "portable-tool"},
		"version":          "0.1.0",
		"platform":         types.ReleasePlatformWindowsX64,
		"programDirectory": `Z:\legacy-disk\old-eucli-box\programs\ai-tools\portable-tool\versions\0.1.0`,
		"status":           "active",
	}
	legacyBytes, err := json.MarshalIndent(legacyCurrent, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy current: %v", err)
	}
	if err := os.WriteFile(filepath.Join(movedPrograms, "portable-tool", "current.json"), legacyBytes, 0o644); err != nil {
		t.Fatalf("write legacy current: %v", err)
	}
	assertToolActiveAndRunnable("relocated-legacy-absolute", movedSys)
}

// TestToolOperationRecoveryAfterDirectoryCopyDoesNotTouchOldDirectory 验证：
// 携带中断 operation.json 复制整个目录后，新实例恢复时只清理新目录下的工作目录，绝不误删旧副本。
func TestToolOperationRecoveryAfterDirectoryCopyDoesNotTouchOldDirectory(t *testing.T) {
	ctx := context.Background()
	oldBase := filepath.Join(t.TempDir(), "old-copy")
	oldPrograms := filepath.Join(oldBase, "programs", "ai-tools")
	oldData := filepath.Join(oldBase, "data")
	now := time.Now().UTC()
	if err := datastorage.WriteStorageVersion(ctx, oldData, datastorage.StorageVersion{Version: "1.4.0", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("WriteStorageVersion() error = %v", err)
	}

	oldSys := newRelocatedToolSystem(t, oldPrograms, oldData)
	contentDir := buildImportToolContents(t, "recover-tool", "0.1.0", "0.1.0", "0.2.0")
	if _, err := oldSys.ImportToolPackage(ctx, writeImportArchive(t, contentDir)); err != nil {
		t.Fatalf("ImportToolPackage() error = %v", err)
	}
	if final := waitSystemToolTerminal(t, oldSys, "recover-tool"); final.Status != types.ArtifactStatusActive {
		t.Fatalf("install state = %#v", final)
	}
	if err := oldSys.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(old) error = %v", err)
	}

	// 在旧副本写入一个模拟中断的 operation.json（使用旧绝对路径）及对应的 work 目录。
	oldWorkDir := filepath.Join(oldPrograms, "recover-tool", "work", "tool-operation-interrupted")
	if err := os.MkdirAll(oldWorkDir, 0o755); err != nil {
		t.Fatalf("mkdir old work dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldWorkDir, "sentinel.txt"), []byte("keep-old"), 0o644); err != nil {
		t.Fatalf("write old sentinel: %v", err)
	}
	record, err := release.NewOperationRecord(
		"tool-operation-interrupted",
		types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "recover-tool"},
		release.OperationActionUpdate,
		"0.1.1",
		oldWorkDir,
	)
	if err != nil {
		t.Fatalf("NewOperationRecord() error = %v", err)
	}
	record.CurrentVersion = "0.1.0"
	record.Phase = types.ArtifactPhaseDownload
	if err := release.WriteOperationRecord(filepath.Join(oldPrograms, "recover-tool", "operation.json"), record); err != nil {
		t.Fatalf("WriteOperationRecord() error = %v", err)
	}

	// 复制整份目录到新位置（保留旧副本不动）。
	newBase := filepath.Join(t.TempDir(), "new-copy", "renamed-box")
	copyTreeForPortabilityTest(t, oldBase, newBase)

	newPrograms := filepath.Join(newBase, "programs", "ai-tools")
	newData := filepath.Join(newBase, "data")
	newSys := newRelocatedToolSystem(t, newPrograms, newData)

	state, err := newSys.ToolInstallState(ctx, "recover-tool")
	if err != nil {
		t.Fatalf("ToolInstallState(new) error = %v", err)
	}
	if state.Status != types.ArtifactStatusActive || state.CurrentVersion != "0.1.0" {
		t.Fatalf("recovered state = %#v", state)
	}

	// 新副本的残留 work 目录应已清理，旧副本的 work 目录必须完好无损。
	newWorkDir := filepath.Join(newPrograms, "recover-tool", "work", "tool-operation-interrupted")
	if _, err := os.Stat(newWorkDir); !os.IsNotExist(err) {
		t.Fatalf("expected new work dir removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(oldWorkDir, "sentinel.txt")); err != nil {
		t.Fatalf("old copy work dir was unexpectedly modified/removed: %v", err)
	}
}
