package main

import (
	"log"

	"eucli-box/pkg/release"
	"eucli-box/pkg/types"
)

// migrateManagedProgramRecords 在启动阶段单线程平滑升级程序区旧版状态记录：
// 将写死本机绝对路径的 current.json / operation.json 原子转为基于当前程序目录的相对定位，
// 损坏条目原样跳过不阻断启动。
func migrateManagedProgramRecords(layout instanceLayout) {
	targets := []struct {
		root string
		kind string
	}{
		{root: layout.toolBodiesRoot, kind: types.ReleaseArtifactKindTool},
		{root: layout.providerPluginSourceDir, kind: types.ReleaseArtifactKindProviderPlugin},
		{root: layout.pluginSourceDir, kind: types.ReleaseArtifactKindPlugin},
	}
	totalMigrated := 0
	totalOpMigrated := 0
	for _, target := range targets {
		report, err := release.MigrateProgramRecords(target.root, target.kind)
		if err != nil {
			log.Printf("程序区状态记录迁移扫描失败（%s）：%v", target.kind, err)
			continue
		}
		totalMigrated += report.Migrated
		totalOpMigrated += report.OperationMigrated
		for _, failure := range report.Errors {
			log.Printf("跳过损坏的程序区状态记录（%s/%s %s）：%v", failure.Artifact.Kind, failure.Artifact.ID, failure.File, failure.Err)
		}
	}
	if totalMigrated > 0 || totalOpMigrated > 0 {
		log.Printf("程序区状态记录已平滑升级为便携相对路径（current.json: %d, operation.json: %d）", totalMigrated, totalOpMigrated)
	}
}
