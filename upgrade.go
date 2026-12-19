package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// upgradeInstallation 原地升级管理程序，并处理三类可恢复问题：
//   - 内核换版/损坏/缺失：包内有合格新内核（摘要为本版固定值）
//     时先用新内核校验现有 config，再原子替换（旧内核暂存
//     .sing-box.old 供回滚）；包内无合格内核且现有内核不合格时
//     明确指引重跑 install.sh 下载补齐，不死拒；
//   - config 损坏/缺失但 state 完好：按 state 重渲染并经内核
//     check 后修复；
//   - unit 与当前环境不一致（旧版/容器差异/加限流前）：重写并
//     重启生效。
//
// 节点身份、端口、密钥始终保留；任一步失败回滚文件、内核与
// 服务状态并验证。
func upgradeInstallation(p uninstallPaths, packageDir, arch string, m *Manager) error {
	// 先清理已知模式临时残留，避免残留文件触发目录严格校验。
	for _, dir := range []string{p.App, p.Data} {
		if err := cleanupOwnTemps(dir); err != nil {
			return err
		}
	}
	if err := verifyOwnedForUpgrade(p); err != nil {
		return err
	}
	u := &uninstaller{paths: p, run: m.run}
	if err := u.serviceIdentity(); err != nil {
		return err
	}
	// load 会恢复损坏的 state（.bak）并对账中断的 apply。
	state, err := m.load()
	if err != nil {
		return err
	}
	if err = fixPermissions(p.Data); err != nil {
		return err
	}
	// 旧安装可能还没有 state 备份，升级时补齐供损坏恢复。
	if _, e := os.Lstat(filepath.Join(p.Data, stateBackupName)); os.IsNotExist(e) {
		if err = m.writeStateBackup(state); err != nil {
			return err
		}
	}
	// 内核评估：现有是否合格、包内是否有合格新内核。
	existingCore := filepath.Join(p.App, "sing-box")
	existingHash, existingErr := digestFile(existingCore)
	existingQualified := existingErr == nil && existingHash == coreBinarySHA256[arch]
	packagedCore, packagedPresent, packagedQualified := packagedCoreQualified(packageDir, arch)
	replaceCore := false
	coreToCheck := m.core
	switch {
	case existingQualified:
		if packagedPresent && !packagedQualified {
			fmt.Println("提示：部署包内内核校验不符（可能是旧版残留），已忽略并保留现有合格内核。")
		}
	case packagedQualified:
		replaceCore = true
		coreToCheck = packagedCore
		// 替换前先确认新内核能运行且版本正确。
		output, e := m.run(packagedCore, "version")
		if e != nil || !strings.HasPrefix(string(output), "sing-box version "+coreVersion+"\n") {
			return withTail("部署包内新内核无法运行或版本不匹配，未修改安装；请删除部署目录后重新运行 bash install.sh 下载", output)
		}
	default:
		reason := "现有内核与本版官方内核不一致"
		if existingErr != nil {
			reason = "现有内核缺失或无法读取"
		}
		if packagedPresent {
			return fmt.Errorf("%s，且部署包内内核校验不符，未修改安装；请删除部署目录后重新运行 bash install.sh，它会下载校验官方内核 %s 后完成升级（节点数据保留）", reason, coreVersion)
		}
		return fmt.Errorf("%s，且部署包内没有可替换的内核，未修改安装；请重新运行 bash install.sh，它会下载校验官方内核 %s 后完成升级（节点数据保留）", reason, coreVersion)
	}
	// config 评估：校验通过则保留；损坏/缺失但 state 完好则
	// 重渲染，经将要使用的内核 check 通过后在事务内修复。
	configPath := filepath.Join(p.Data, "config.json")
	var repairedConfig []byte
	if output, e := m.run(coreToCheck, "check", "-c", configPath); e != nil {
		rendered, renderErr := render(state, m.listen)
		if renderErr != nil {
			return renderErr
		}
		temp, tempErr := os.CreateTemp(p.Data, ".validate-*.json")
		if tempErr != nil {
			return friendlyError(tempErr)
		}
		tempPath := temp.Name()
		defer os.Remove(tempPath)
		if _, tempErr = temp.Write(rendered); tempErr == nil {
			tempErr = temp.Close()
		} else {
			temp.Close()
		}
		if tempErr != nil {
			return friendlyError(tempErr)
		}
		if checkOutput, checkErr := m.run(coreToCheck, "check", "-c", tempPath); checkErr != nil {
			return withTail("现有节点配置校验失败，且按状态重渲染仍未通过，未修改安装", checkOutput)
		}
		_ = output
		repairedConfig = rendered
		fmt.Println("提示：现有 config.json 损坏或缺失，将按节点状态重新生成（节点与密钥不变）。")
	}
	active, enabled, err := serviceFlags(m.run)
	if err != nil {
		return err
	}
	newManager := filepath.Join(packageDir, "bin", "linux-"+arch, "nodes")
	if info, e := os.Lstat(newManager); e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("部署包管理程序缺失或为空，未执行升级")
	}
	currentUnit, err := os.ReadFile(p.Unit)
	if err != nil {
		return friendlyError(err)
	}
	wantedUnit := serviceUnitFor(inContainer())
	unitChanged := string(currentUnit) != wantedUnit
	previous, err := captureFiles(filepath.Join(p.App, "nodes"), filepath.Join(p.App, ".managed"), filepath.Join(p.App, ".ownership.json"), p.Unit, configPath)
	if err != nil {
		return err
	}
	serviceTouched := false
	coreReplaced := false
	hadExistingCore := existingErr == nil
	coreBackup := filepath.Join(p.App, ".sing-box.old")
	var rollbackOnce sync.Once
	var rollbackErr error
	rollback := func(cause error) error {
		rollbackOnce.Do(func() {
			var failures []error
			failures = append(failures, restoreFiles(previous))
			if coreReplaced {
				// 恢复旧内核：删新内核、暂存改回原名（原本缺失则
				// 只删新内核，回到缺失状态）。
				if e := os.Remove(existingCore); e != nil && !os.IsNotExist(e) {
					failures = append(failures, friendlyError(e))
				} else if hadExistingCore {
					if e = os.Rename(coreBackup, existingCore); e != nil {
						failures = append(failures, friendlyError(e))
					} else {
						syncDir(p.App)
					}
				}
			}
			if unitChanged {
				_, e := m.run("systemctl", "daemon-reload")
				failures = append(failures, e)
			}
			if serviceTouched || coreReplaced || unitChanged {
				action := "disable"
				if enabled {
					action = "enable"
				}
				_, e := m.run("systemctl", action, unitName)
				failures = append(failures, e)
				if active {
					// 用 restart 使恢复的 unit/内核真正生效，并验证。
					if output, e := m.run("systemctl", "restart", unitName); e != nil {
						failures = append(failures, withTail("回滚后重启服务失败", output))
					} else if len(state.Nodes) > 0 {
						failures = append(failures, m.waitStable(state.Nodes))
					}
				} else {
					_, e = m.run("systemctl", "stop", unitName)
					failures = append(failures, e)
				}
			}
			if errors.Join(failures...) != nil {
				rollbackErr = fmt.Errorf("%w；恢复未全部成功，请保留当前部署包重试升级", cause)
			} else {
				rollbackErr = fmt.Errorf("%w；已恢复原管理程序与内核，节点配置未修改", cause)
			}
		})
		return rollbackErr
	}
	unregister := registerInterrupt(func() error { return rollback(errInterrupted) })
	defer unregister()

	if replaceCore {
		// 先把新内核流式复制到临时文件，再暂存旧内核、原子就位；
		// 中途崩溃由 cleanupOwnTemps 恢复 .sing-box.old。
		if err = copyFileAtomic(packagedCore, filepath.Join(p.App, ".sing-box.new-core"), 0755, ".sing-box.new-*"); err != nil {
			return rollback(err)
		}
		// copyFileAtomic 的目标名即临时就位文件，下面改名替换。
		staged := filepath.Join(p.App, ".sing-box.new-core")
		if existingErr == nil {
			if err = os.Rename(existingCore, coreBackup); err != nil {
				os.Remove(staged)
				return rollback(friendlyError(err))
			}
			coreReplaced = true
		}
		if err = os.Rename(staged, existingCore); err != nil {
			os.Remove(staged)
			return rollback(friendlyError(err))
		}
		coreReplaced = true
		syncDir(p.App)
		if err = checkInterrupted(); err != nil {
			return rollback(err)
		}
	}
	if err = copyFileAtomic(newManager, filepath.Join(p.App, "nodes"), 0755, ".nodes-*"); err != nil {
		return rollback(err)
	}
	if err = atomicWrite(filepath.Join(p.App, ".managed"), []byte(version+"\n"), 0600); err != nil {
		return rollback(err)
	}
	if unitChanged {
		if err = atomicWrite(p.Unit, []byte(wantedUnit), 0644); err != nil {
			return rollback(err)
		}
		if output, err := m.run("systemctl", "daemon-reload"); err != nil {
			return rollback(withTail("更新服务文件后刷新 systemd 失败", output))
		}
	}
	if repairedConfig != nil {
		if err = atomicWrite(configPath, repairedConfig, 0600); err != nil {
			return rollback(err)
		}
	}
	if err = saveOwnership(p); err != nil {
		return rollback(err)
	}
	if err = checkInterrupted(); err != nil {
		return rollback(err)
	}
	if len(state.Nodes) > 0 {
		if !enabled {
			serviceTouched = true
			if output, err := m.run("systemctl", "enable", unitName); err != nil {
				return rollback(withTail("恢复服务自启失败", output))
			}
		}
		if !active || unitChanged || coreReplaced || repairedConfig != nil {
			// 服务未运行则启动；unit/内核/config 变了则重启生效，
			// 并轮询确认稳定运行。
			serviceTouched = true
			action := "start"
			if active {
				action = "restart"
			} else {
				m.run("systemctl", "reset-failed", unitName)
			}
			if output, err := m.run("systemctl", action, unitName); err != nil {
				return rollback(withTail("恢复节点服务失败。"+logHint, output))
			}
			if err = m.waitStable(state.Nodes); err != nil {
				return rollback(err)
			}
		}
	}
	if coreReplaced {
		// 升级成功后删除旧内核暂存。
		if err = os.Remove(coreBackup); err != nil && !os.IsNotExist(err) {
			fmt.Println("提示：旧内核暂存文件未能删除，下次升级/卸载时会自动清理：" + coreBackup)
		} else {
			syncDir(p.App)
		}
	}
	message := "升级完成：" + version + "。已有节点、端口和密钥已保留。"
	if replaceCore {
		message += "内核已更新为 Sing-box " + coreVersion + "。"
	}
	if repairedConfig != nil {
		message += "config.json 已按节点状态修复。"
	}
	fmt.Println(message)
	return nil
}
