package release

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eucli-box/pkg/types"
)

func copyDirectoryTree(t *testing.T, source string, target string) {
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
		t.Fatalf("copy directory tree %s -> %s: %v", source, target, err)
	}
}

func readRawCurrentJSON(t *testing.T, artifactRoot string) map[string]any {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(artifactRoot, "current.json"))
	if err != nil {
		t.Fatalf("read current.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("unmarshal current.json: %v", err)
	}
	return doc
}

// TestProgramStorePersistsRelativePathAndSurvivesDirectoryMove 验证：
// 1. Activate 与 Restore 落盘的 current.json 使用相对当前程序目录的定位（"versions/<version>"），不含盘符或本机绝对路径；
// 2. 把整个程序目录搬移到新的外层层级并改名、删除原目录后，Current() 仍正常解析到新位置下的版本目录。
func TestProgramStorePersistsRelativePathAndSurvivesDirectoryMove(t *testing.T) {
	originParent := filepath.Join(t.TempDir(), "origin-box", "programs", "ai-tools")
	originRoot := filepath.Join(originParent, "demo")
	identity := types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "demo"}

	store, err := NewProgramStore(originRoot, identity)
	if err != nil {
		t.Fatalf("NewProgramStore(origin) error = %v", err)
	}
	first, _ := prepareTestVersion(t, store, "0.1.0")
	if err := store.Activate(context.Background(), first, ""); err != nil {
		t.Fatalf("Activate(0.1.0) error = %v", err)
	}

	rawAfterActivate := readRawCurrentJSON(t, originRoot)
	programDir, _ := rawAfterActivate["programDirectory"].(string)
	if programDir != "versions/0.1.0" {
		t.Fatalf("persisted programDirectory after Activate = %q, want %q", programDir, "versions/0.1.0")
	}
	if filepath.IsAbs(programDir) || strings.Contains(programDir, ":") {
		t.Fatalf("persisted programDirectory must be portable relative path, got %q", programDir)
	}

	second, _ := prepareTestVersion(t, store, "0.1.1")
	if err := store.Activate(context.Background(), second, "0.1.0"); err != nil {
		t.Fatalf("Activate(0.1.1) error = %v", err)
	}
	if err := store.Restore(context.Background(), "0.1.0"); err != nil {
		t.Fatalf("Restore(0.1.0) error = %v", err)
	}
	rawAfterRestore := readRawCurrentJSON(t, originRoot)
	if got, _ := rawAfterRestore["programDirectory"].(string); got != "versions/0.1.0" {
		t.Fatalf("persisted programDirectory after Restore = %q, want %q", got, "versions/0.1.0")
	}

	// 整体搬移到新的外层嵌套目录并改名，随后彻底删除旧目录。
	relocatedParent := filepath.Join(t.TempDir(), "moved-drive", "nested", "renamed-box", "programs", "ai-tools")
	relocatedRoot := filepath.Join(relocatedParent, "demo")
	copyDirectoryTree(t, originRoot, relocatedRoot)
	if err := os.RemoveAll(originParent); err != nil {
		t.Fatalf("remove origin parent: %v", err)
	}

	relocatedStore, err := NewProgramStore(relocatedRoot, identity)
	if err != nil {
		t.Fatalf("NewProgramStore(relocated) error = %v", err)
	}
	current, err := relocatedStore.Current()
	if err != nil {
		t.Fatalf("Current() after directory move error = %v", err)
	}
	wantDir := filepath.Join(relocatedRoot, "versions", "0.1.0")
	if current.Version != "0.1.0" || filepath.Clean(current.ProgramDirectory) != filepath.Clean(wantDir) {
		t.Fatalf("Current() after move = %#v, want version=0.1.0 dir=%s", current, wantDir)
	}
}

// TestProgramStoreReadsLegacyAbsoluteCurrentRecordAfterMove 验证旧版写死绝对路径的
// current.json（含 Windows 盘符路径、斜杠盘符路径、UNC 路径与 POSIX 绝对路径）
// 在整体搬移目录后仍能平滑读取，且一律绑定到当前目录而非旧目录（即使旧目录仍存在）。
func TestProgramStoreReadsLegacyAbsoluteCurrentRecordAfterMove(t *testing.T) {
	identity := types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "demo"}
	// 制造一个同时存在于磁盘上的“旧目录副本”，确保读取绝不会误指向旧目录。
	oldExistingDir := filepath.Join(t.TempDir(), "old-box", "programs", "ai-tools", "demo")
	oldStore, err := NewProgramStore(oldExistingDir, identity)
	if err != nil {
		t.Fatalf("NewProgramStore(old) error = %v", err)
	}
	oldPrepared, _ := prepareTestVersion(t, oldStore, "0.1.0")

	legacyPaths := []struct {
		name string
		path string
	}{
		{name: "windows-backslash-other-drive", path: `Z:\legacy-drive\old-eucli-box\programs\ai-tools\demo\versions\0.1.0`},
		{name: "windows-slash-other-drive", path: `D:/moved/eucli-box/programs/ai-tools/demo/versions/0.1.0`},
		{name: "windows-unc-path", path: `\\fileserver\share\eucli-box\programs\ai-tools\demo\versions\0.1.0`},
		{name: "posix-absolute-path", path: `/opt/old-user/eucli-box/programs/ai-tools/demo/versions/0.1.0`},
		{name: "existing-old-copy-path", path: oldPrepared.Directory},
	}

	for _, tc := range legacyPaths {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestProgramStore(t)
			prepared, _ := prepareTestVersion(t, store, "0.1.0")

			legacyRecord := map[string]any{
				"schemaVersion":    1,
				"artifact":         identity,
				"version":          "0.1.0",
				"platform":         types.ReleasePlatformWindowsX64,
				"programDirectory": tc.path,
				"status":           "active",
			}
			if err := writeJSONAtomic(filepath.Join(store.root, "current.json"), legacyRecord); err != nil {
				t.Fatalf("write legacy current.json: %v", err)
			}

			current, err := store.Current()
			if err != nil {
				t.Fatalf("Current() on legacy %s error = %v", tc.name, err)
			}
			if current.Version != "0.1.0" || filepath.Clean(current.ProgramDirectory) != filepath.Clean(prepared.Directory) {
				t.Fatalf("Current() = %#v, want version=0.1.0 dir=%s", current, prepared.Directory)
			}
		})
	}
}

// TestProgramStoreRejectsInvalidCurrentDirectoryVariants 验证严格安全边界：
// 无论是旧版 v1 还是新版 v2，路径越界、版本不一致、发布物身份不匹配或无关目录都必须拒绝。
func TestProgramStoreRejectsInvalidCurrentDirectoryVariants(t *testing.T) {
	identity := types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "demo"}
	store := newTestProgramStore(t)
	prepared, _ := prepareTestVersion(t, store, "0.1.0")

	cases := []struct {
		name          string
		schemaVersion int
		programDir    string
	}{
		{name: "v1-unrelated-dir", schemaVersion: 1, programDir: filepath.Join(t.TempDir(), "elsewhere")},
		{name: "v1-wrong-version", schemaVersion: 1, programDir: `C:\old\eucli-box\programs\ai-tools\demo\versions\0.2.0`},
		{name: "v1-wrong-artifact-id", schemaVersion: 1, programDir: `C:\old\eucli-box\programs\ai-tools\foreign\versions\0.1.0`},
		{name: "v1-traversal", schemaVersion: 1, programDir: `C:\old\..\demo\versions\0.1.0`},
		{name: "v1-relative-escape", schemaVersion: 1, programDir: `../demo/versions/0.1.0`},
		{name: "v2-rejects-absolute-even-matching", schemaVersion: 2, programDir: prepared.Directory},
		{name: "v2-rejects-backslash", schemaVersion: 2, programDir: `versions\0.1.0`},
		{name: "v2-rejects-wrong-version", schemaVersion: 2, programDir: `versions/0.2.0`},
		{name: "v2-rejects-empty", schemaVersion: 2, programDir: ``},
		{name: "unknown-schema-version", schemaVersion: 3, programDir: `versions/0.1.0`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := map[string]any{
				"schemaVersion":    tc.schemaVersion,
				"artifact":         identity,
				"version":          "0.1.0",
				"platform":         types.ReleasePlatformWindowsX64,
				"programDirectory": tc.programDir,
				"status":           "active",
			}
			if err := writeJSONAtomic(filepath.Join(store.root, "current.json"), record); err != nil {
				t.Fatalf("write current.json: %v", err)
			}
			if _, err := store.Current(); err == nil {
				t.Fatalf("Current() for %s unexpectedly succeeded", tc.name)
			}
		})
	}
}

// TestMigrateProgramRecordsUpgradesLegacyAndIsolatesCorrupted 验证批量启动迁移：
// 1. 合法旧版 current.json 与残留旧版绝对路径 operation.json 均原子升级为相对定位格式；
// 2. 再次执行幂等（零改写）；
// 3. 损坏的兄弟记录被隔离跳过、原样留存且不阻断其他合法发布物迁移。
func TestMigrateProgramRecordsUpgradesLegacyAndIsolatesCorrupted(t *testing.T) {
	categoryRoot := filepath.Join(t.TempDir(), "programs", "ai-tools")
	validIdentity := types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "demo"}
	validRoot := filepath.Join(categoryRoot, "demo")
	validStore, err := NewProgramStore(validRoot, validIdentity)
	if err != nil {
		t.Fatalf("NewProgramStore(valid) error = %v", err)
	}
	prepareTestVersion(t, validStore, "0.1.0")

	legacyCurrent := map[string]any{
		"schemaVersion":    1,
		"artifact":         validIdentity,
		"version":          "0.1.0",
		"platform":         types.ReleasePlatformWindowsX64,
		"programDirectory": `Z:\legacy-drive\old-box\programs\ai-tools\demo\versions\0.1.0`,
		"status":           "active",
	}
	if err := writeJSONAtomic(filepath.Join(validRoot, "current.json"), legacyCurrent); err != nil {
		t.Fatalf("write legacy current.json: %v", err)
	}
	legacyOp, err := NewOperationRecord("op-legacy-1", validIdentity, OperationActionUpdate, "0.1.1", `Z:\legacy-drive\old-box\programs\ai-tools\demo\work\op-legacy-1`)
	if err != nil {
		t.Fatalf("NewOperationRecord() error = %v", err)
	}
	legacyOp.Result = OperationResultFailed
	legacyOp.ErrorCode = types.ArtifactErrorProbeFailed
	if err := WriteOperationRecord(filepath.Join(validRoot, "operation.json"), legacyOp); err != nil {
		t.Fatalf("WriteOperationRecord() error = %v", err)
	}

	// 放置一个损坏的兄弟目录。
	brokenRoot := filepath.Join(categoryRoot, "broken")
	if err := os.MkdirAll(brokenRoot, 0o755); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brokenRoot, "current.json"), []byte(`{"broken":true}`), 0o644); err != nil {
		t.Fatalf("write broken current.json: %v", err)
	}

	report, err := MigrateProgramRecords(categoryRoot, types.ReleaseArtifactKindTool)
	if err != nil {
		t.Fatalf("MigrateProgramRecords() error = %v", err)
	}
	if report.Migrated != 1 || report.OperationMigrated != 1 || len(report.Errors) != 1 {
		t.Fatalf("first report = %#v, want Migrated=1 OperationMigrated=1 Errors=1", report)
	}

	// 核验升级后的磁盘内容。
	migratedDoc := readRawCurrentJSON(t, validRoot)
	if got, _ := migratedDoc["programDirectory"].(string); got != "versions/0.1.0" {
		t.Fatalf("migrated current.json programDirectory = %q, want versions/0.1.0", got)
	}
	if sv, _ := migratedDoc["schemaVersion"].(float64); int(sv) != currentProgramSchemaVersion {
		t.Fatalf("migrated current.json schemaVersion = %v, want %d", migratedDoc["schemaVersion"], currentProgramSchemaVersion)
	}
	migratedOp, err := ReadOperationRecord(filepath.Join(validRoot, "operation.json"))
	if err != nil {
		t.Fatalf("ReadOperationRecord() error = %v", err)
	}
	if migratedOp.WorkDirectory != "work/op-legacy-1" {
		t.Fatalf("migrated operation.json workDirectory = %q, want work/op-legacy-1", migratedOp.WorkDirectory)
	}
	brokenRaw, err := os.ReadFile(filepath.Join(brokenRoot, "current.json"))
	if err != nil || string(brokenRaw) != `{"broken":true}` {
		t.Fatalf("broken current.json unexpectedly modified: %q err=%v", string(brokenRaw), err)
	}

	// 二次执行必须幂等：已升级条目直接跳过。
	secondReport, err := MigrateProgramRecords(categoryRoot, types.ReleaseArtifactKindTool)
	if err != nil {
		t.Fatalf("second MigrateProgramRecords() error = %v", err)
	}
	if secondReport.Migrated != 0 || secondReport.OperationMigrated != 0 || secondReport.Skipped != 1 || len(secondReport.Errors) != 1 {
		t.Fatalf("second report = %#v, want Migrated=0 OperationMigrated=0 Skipped=1 Errors=1", secondReport)
	}
}

// TestResolveOperationWorkDirectoryBounds 验证操作工作目录解析始终受限于当前程序根目录：
// 兼容相对路径与旧版绝对路径，并拒绝越界、跨发布物或跨操作 ID 的路径。
func TestResolveOperationWorkDirectoryBounds(t *testing.T) {
	programRoot := filepath.Join(t.TempDir(), "programs", "ai-tools", "demo")
	identity := types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "demo"}
	want := filepath.Join(programRoot, "work", "op-42")

	validCases := []string{
		"work/op-42",
		`work\op-42`,
		`Z:\old-drive\old-box\programs\ai-tools\demo\work\op-42`,
		`/opt/old-box/programs/ai-tools/demo/work/op-42`,
	}
	for _, raw := range validCases {
		record, err := NewOperationRecord("op-42", identity, OperationActionUpdate, "0.2.0", raw)
		if err != nil {
			t.Fatalf("NewOperationRecord(%q) error = %v", raw, err)
		}
		got, err := ResolveOperationWorkDirectory(programRoot, record)
		if err != nil {
			t.Fatalf("ResolveOperationWorkDirectory(%q) error = %v", raw, err)
		}
		if filepath.Clean(got) != filepath.Clean(want) {
			t.Fatalf("ResolveOperationWorkDirectory(%q) = %q, want %q", raw, got, want)
		}
	}

	invalidCases := []string{
		"work/other-op",
		"../demo/work/op-42",
		`Z:\old-drive\foreign\work\op-42`,
		`Z:\old-drive\demo\versions\op-42`,
		`Z:\old-drive\..\demo\work\op-42`,
		filepath.Join(t.TempDir(), "elsewhere"),
	}
	for _, raw := range invalidCases {
		record, err := NewOperationRecord("op-42", identity, OperationActionUpdate, "0.2.0", raw)
		if err != nil {
			t.Fatalf("NewOperationRecord(%q) error = %v", raw, err)
		}
		if _, err := ResolveOperationWorkDirectory(programRoot, record); err == nil {
			t.Fatalf("ResolveOperationWorkDirectory(%q) unexpectedly succeeded", raw)
		}
	}
}
