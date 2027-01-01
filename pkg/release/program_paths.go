package release

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"eucli-box/pkg/types"
)

const (
	versionsSubdirectory = "versions"
	workSubdirectory     = "work"
)

// ProgramMigrationFailure 记录单个发布物状态记录平滑迁移失败的详情；
// 失败条目保持磁盘现场不动，不影响其余发布物与宿主启动。
type ProgramMigrationFailure struct {
	Artifact types.ReleaseArtifactIdentity
	File     string
	Err      error
}

// ProgramMigrationReport 汇总某一发布物类别程序区的平滑迁移结果。
type ProgramMigrationReport struct {
	Migrated          int
	OperationMigrated int
	Skipped           int
	Errors            []ProgramMigrationFailure
}

// RelativeVersionDirectory 返回版本目录相对当前发布物程序根目录的规范路径（统一使用 `/`）。
func RelativeVersionDirectory(version string) string {
	return versionsSubdirectory + "/" + strings.TrimSpace(version)
}

// RelativeOperationWorkDirectory 返回操作工作目录相对当前发布物程序根目录的规范路径（统一使用 `/`）。
func RelativeOperationWorkDirectory(operationID string) string {
	return workSubdirectory + "/" + strings.TrimSpace(operationID)
}

// ResolveOperationWorkDirectory 把操作记录里的工作目录解析为当前发布物程序根目录下的实时绝对路径。
// 同时兼容新版相对路径（"work/<operationId>"）与旧版写死的本机绝对路径（.../<id>/work/<operationId>），
// 且一律约束在当前 programRoot/work/<operationId> 内，绝不触碰外部目录或搬移前的旧目录。
func ResolveOperationWorkDirectory(programRoot string, record OperationRecord) (string, error) {
	if err := validateIdentity(record.Artifact); err != nil {
		return "", err
	}
	if err := ValidateOperationID(record.OperationID); err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(programRoot))
	if err != nil {
		return "", fmt.Errorf("解析发布物程序根目录失败：%w", err)
	}
	absRoot = filepath.Clean(absRoot)
	if filepath.Base(absRoot) != record.Artifact.ID {
		return "", fmt.Errorf("发布物程序根目录与操作记录身份不一致")
	}
	expectedRel := RelativeOperationWorkDirectory(record.OperationID)
	raw := strings.TrimSpace(record.WorkDirectory)
	if raw == "" {
		return "", fmt.Errorf("操作记录工作目录不能为空")
	}
	if isCanonicalRelativePath(raw, expectedRel) || isLegacyArtifactSubpath(raw, record.Artifact.ID, workSubdirectory, record.OperationID) {
		return filepath.Join(absRoot, workSubdirectory, record.OperationID), nil
	}
	return "", fmt.Errorf("操作记录工作目录与发布物操作边界不一致")
}

// MigrateProgramRecords 扫描单个发布物类别程序根目录，将旧版写死本机绝对路径的
// current.json 与残留旧版绝对路径的 operation.json 平滑升级为基于程序目录的相对定位格式。
// 目录不存在时返回空报告且不报错；单个条目损坏时仅记入 Errors 并保留现场，绝不阻断其余条目。
func MigrateProgramRecords(categoryRoot string, kind string) (ProgramMigrationReport, error) {
	var report ProgramMigrationReport
	if err := validateIdentity(types.ReleaseArtifactIdentity{Kind: kind, ID: "probe"}); err != nil {
		return report, err
	}
	entries, err := os.ReadDir(categoryRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, fmt.Errorf("读取发布物程序根目录失败：%w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		artifactID := entry.Name()
		identity := types.ReleaseArtifactIdentity{Kind: kind, ID: artifactID}
		if err := validateIdentity(identity); err != nil {
			continue
		}
		artifactRoot := filepath.Join(categoryRoot, artifactID)
		store, err := NewProgramStore(artifactRoot, identity)
		if err != nil {
			continue
		}
		migrated, migrateErr := store.MigrateCurrentRecord()
		switch {
		case migrateErr != nil:
			report.Errors = append(report.Errors, ProgramMigrationFailure{
				Artifact: identity,
				File:     "current.json",
				Err:      migrateErr,
			})
		case migrated:
			report.Migrated++
		default:
			report.Skipped++
		}
		opMigrated, opErr := migrateOperationRecord(artifactRoot, identity)
		if opErr != nil {
			report.Errors = append(report.Errors, ProgramMigrationFailure{
				Artifact: identity,
				File:     "operation.json",
				Err:      opErr,
			})
		} else if opMigrated {
			report.OperationMigrated++
		}
	}
	return report, nil
}

// migrateOperationRecord 把残留旧版绝对路径的 operation.json 平滑升级为相对工作目录。
func migrateOperationRecord(artifactRoot string, identity types.ReleaseArtifactIdentity) (bool, error) {
	operationFile := filepath.Join(artifactRoot, "operation.json")
	record, err := ReadOperationRecord(operationFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if record.Artifact != identity {
		return false, fmt.Errorf("操作记录身份与程序根目录不一致")
	}
	expectedRel := RelativeOperationWorkDirectory(record.OperationID)
	if strings.TrimSpace(record.WorkDirectory) == expectedRel {
		return false, nil
	}
	if _, err := ResolveOperationWorkDirectory(artifactRoot, record); err != nil {
		return false, err
	}
	record.WorkDirectory = expectedRel
	if err := WriteOperationRecord(operationFile, record); err != nil {
		return false, err
	}
	return true, nil
}

// resolveCurrentProgramDirectory 按 schemaVersion 校验并把 current.json 中的程序目录
// 解析为当前程序根目录下的实时绝对路径；返回值同时标明该记录是否需要平滑升级到最新格式。
func resolveCurrentProgramDirectory(root string, identity types.ReleaseArtifactIdentity, record currentProgramRecord) (string, bool, error) {
	expectedRel := RelativeVersionDirectory(record.Version)
	expectedDir := filepath.Join(root, versionsSubdirectory, record.Version)
	raw := strings.TrimSpace(record.ProgramDirectory)
	if raw == "" {
		return "", false, fmt.Errorf("当前版本程序目录无效")
	}
	switch record.SchemaVersion {
	case currentProgramSchemaVersion:
		if raw != expectedRel {
			return "", false, fmt.Errorf("当前版本程序目录与版本记录不一致")
		}
		return expectedDir, false, nil
	case legacyCurrentProgramSchemaVersion:
		if raw == expectedRel || isLegacyArtifactSubpath(raw, identity.ID, versionsSubdirectory, record.Version) {
			return expectedDir, true, nil
		}
		return "", false, fmt.Errorf("当前版本程序目录与版本记录不一致")
	default:
		return "", false, fmt.Errorf("当前版本记录 schemaVersion 无效")
	}
}

func isCanonicalRelativePath(raw string, expectedRel string) bool {
	if isAnyPlatformAbsolutePath(raw) {
		return false
	}
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	return normalized == expectedRel
}

// isLegacyArtifactSubpath 判断 raw 是否为旧版写死的任意平台绝对路径，且末尾三段严格匹配
// "<artifactID>/<subDir>/<leaf>"（同时拒绝任何 "." / ".." 穿越段）。
func isLegacyArtifactSubpath(raw string, artifactID string, subDir string, leaf string) bool {
	segments, ok := splitLegacyAbsoluteSegments(raw)
	if !ok || len(segments) < 3 {
		return false
	}
	n := len(segments)
	return segments[n-3] == artifactID && segments[n-2] == subDir && segments[n-1] == leaf
}

func splitLegacyAbsoluteSegments(raw string) ([]string, bool) {
	trimmed := strings.TrimSpace(raw)
	body, ok := stripAbsoluteRootPrefix(trimmed)
	if !ok {
		return nil, false
	}
	slashed := strings.ReplaceAll(body, "\\", "/")
	slashed = strings.Trim(slashed, "/")
	if slashed == "" {
		return nil, false
	}
	parts := strings.Split(slashed, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, false
		}
	}
	return parts, true
}

func stripAbsoluteRootPrefix(raw string) (string, bool) {
	if len(raw) >= 3 && isASCIIAlpha(raw[0]) && raw[1] == ':' && (raw[2] == '\\' || raw[2] == '/') {
		return raw[3:], true
	}
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, "//") {
		return raw[2:], true
	}
	if strings.HasPrefix(raw, "/") {
		return raw[1:], true
	}
	return "", false
}

func isAnyPlatformAbsolutePath(raw string) bool {
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) {
		return true
	}
	return len(raw) >= 2 && isASCIIAlpha(raw[0]) && raw[1] == ':'
}

func isASCIIAlpha(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}
