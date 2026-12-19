package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// verifyPackage 在 Go 层复核部署包 SHA256SUMS 并校验管理程序的
// ELF 架构，避免只靠 install.sh 校验时直接运行 nodes install 可绕过，
// 或传错架构包把管理程序换成不可执行文件。sing-box 内核不再随包
// 提供，由 install.sh 安装时从官方发行版下载并校验发行包摘要；这里
// 再用内置的内核二进制摘要复核，requireCore 为真（全新安装）时
// 内核缺失或摘要不符直接取消，升级时内核可缺席（保留现有内核），
// 但只要部署目录里有内核文件就必须摘要相符。
func verifyPackage(packageDir, arch string, requireCore bool) error {
	return verifyPackageMode(packageDir, arch, requireCore, false)
}

// verifyPackageForUpgrade 是升级入口的包校验：包内内核可缺席，
// 包内有不合格内核（旧版残留/下载损坏）时也不在此硬拒——升级
// 逻辑会判断现有内核是否合格：合格则忽略包内内核继续升级，
// 不合格则给出重新下载的指引，避免升级死路。
func verifyPackageForUpgrade(packageDir, arch string) error {
	return verifyPackageMode(packageDir, arch, false, true)
}

func verifyPackageMode(packageDir, arch string, requireCore, tolerateBadCore bool) error {
	file, err := os.Open(filepath.Join(packageDir, "SHA256SUMS"))
	if err != nil {
		return errors.New("部署包缺少 SHA256SUMS，无法校验完整性，已取消安装")
	}
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	file.Close()
	if err != nil || len(data) > 1024*1024 {
		return errors.New("部署包摘要清单无效，已取消安装")
	}
	wanted, err := checksumList(data)
	if err != nil {
		return err
	}
	if wanted["bin/linux-"+arch+"/nodes"] == "" {
		return fmt.Errorf("部署包摘要清单缺少 %s，已取消安装", "bin/linux-"+arch+"/nodes")
	}
	for name, hash := range wanted {
		target := filepath.Join(packageDir, filepath.FromSlash(name))
		info, e := os.Lstat(target)
		if e != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("部署包文件缺失或不是普通文件：%s，已取消安装", name)
		}
		actual, e := digestFile(target)
		if e != nil || actual != hash {
			return fmt.Errorf("部署包校验失败：%s，已取消安装", name)
		}
	}
	if err = verifyELF(filepath.Join(packageDir, "bin", "linux-"+arch, "nodes"), arch); err != nil {
		return err
	}
	core := filepath.Join(packageDir, "bin", "linux-"+arch, "sing-box")
	info, e := os.Lstat(core)
	if e != nil {
		if requireCore {
			return errors.New("未找到已下载的 sing-box 内核，请通过 bash install.sh 安装（会自动下载并校验官方内核）")
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("已下载的 sing-box 内核不是普通文件，已取消安装；请删除部署目录后重新运行 bash install.sh")
	}
	if err = verifyELF(core, arch); err != nil {
		if tolerateBadCore {
			return nil
		}
		return err
	}
	actual, e := digestFile(core)
	if e != nil || actual != coreBinarySHA256[arch] {
		if tolerateBadCore {
			return nil
		}
		return fmt.Errorf("sing-box 内核校验失败（与官方 %s 发行版不一致），已取消安装；请删除部署目录后重新运行 bash install.sh 下载", coreVersion)
	}
	return nil
}

// packagedCoreQualified 判断部署包内是否有合格的新内核（存在、
// 普通文件、ELF 架构正确、摘要等于本版固定值）。返回路径与
// 是否存在文件，调用方据此决定替换/忽略/指引重新下载。
func packagedCoreQualified(packageDir, arch string) (path string, present, qualified bool) {
	path = filepath.Join(packageDir, "bin", "linux-"+arch, "sing-box")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return path, err == nil, false
	}
	if verifyELF(path, arch) != nil {
		return path, true, false
	}
	actual, err := digestFile(path)
	return path, true, err == nil && actual == coreBinarySHA256[arch]
}

func verifyELF(path, arch string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	header := make([]byte, 20)
	if _, err = io.ReadFull(file, header); err != nil {
		return fmt.Errorf("部署包程序不完整：%s，已取消安装", filepath.Base(path))
	}
	machine := map[string]uint16{"amd64": 62, "arm64": 183}[arch]
	// ELF magic、64 位、小端、e_machine 与当前架构一致才可执行。
	if string(header[:4]) != "\x7fELF" || header[4] != 2 || header[5] != 1 ||
		binary.LittleEndian.Uint16(header[18:20]) != machine {
		return fmt.Errorf("部署包程序架构不匹配：%s，请确认下载了 linux-%s 部署包", filepath.Base(path), arch)
	}
	return nil
}

// cleanupHalfInstall 处理上次安装中途崩溃的半成品：残留全部是
// 本工具已知文件、能识别归属（unit/launcher 内容命中或目录内
// 只有已知文件名）、且没有节点数据时，自动清理已知残留以便
// 重跑 install；有节点数据或未知文件时不自动删（返回未清理，
// 由 freshInstallPaths 给出指引）。
func cleanupHalfInstall(p uninstallPaths, run commandRunner) (bool, error) {
	residuals := residualPaths([]string{p.App, p.Data, p.Unit, p.Launcher})
	if len(residuals) == 0 {
		return false, nil
	}
	// 有节点数据（state 含节点或无法解析）绝不自动删。
	if data, err := readLimited(filepath.Join(p.Data, "state.json"), 1024*1024); err == nil {
		if s, parseErr := parseState(data); parseErr != nil || len(s.Nodes) > 0 {
			return false, nil
		}
	}
	knownApp := map[string]bool{"nodes": true, "sing-box": true, ".managed": true, ".ownership.json": true}
	knownData := map[string]bool{"config.json": true, "state.json": true, "links.txt": true, stateBackupName: true, pendingName: true}
	for _, item := range []struct {
		dir   string
		known map[string]bool
	}{{p.App, knownApp}, {p.Data, knownData}} {
		entries, err := os.ReadDir(item.dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, nil // 不是目录等异常，交给 freshInstallPaths 报错
		}
		for _, entry := range entries {
			if ownTempName(entry.Name()) || entry.Name() == ".sing-box.old" {
				continue
			}
			info, e := entry.Info()
			if !item.known[entry.Name()] || e != nil || !info.Mode().IsRegular() {
				return false, nil
			}
		}
	}
	for _, path := range []string{p.Unit, p.Launcher} {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			return false, nil
		}
	}
	unitOurs := false
	if unit, err := os.ReadFile(p.Unit); err == nil {
		if !recognizedServiceUnit(string(unit)) {
			return false, nil
		}
		unitOurs = true
	}
	if launcher, err := os.ReadFile(p.Launcher); err == nil && string(launcher) != launcherBody {
		return false, nil
	}
	if !recognizableInstallation(p) && !unitOurs {
		// 目录里只有已知文件名也算可识别（崩溃可能发生在写
		// unit/launcher 之前）；但 app/data 都是空目录时同样清理。
		onlyDirs := true
		for _, dir := range []string{p.App, p.Data} {
			if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
				// 有已知文件但无身份标记：仍可能是半成品，
				// 文件名集合已在上面严格限定，允许清理。
				_ = entries
			} else if err != nil && !os.IsNotExist(err) {
				onlyDirs = false
			}
		}
		if !onlyDirs {
			return false, nil
		}
	}
	var failures []error
	remove := func(path string) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			failures = append(failures, friendlyError(err))
		}
	}
	for _, dir := range []string{p.App, p.Data} {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, entry := range entries {
				remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
	remove(p.Unit)
	remove(p.Launcher)
	remove(p.App)
	remove(p.Data)
	for _, dir := range []string{filepath.Dir(p.App), filepath.Dir(p.Data), filepath.Dir(p.Unit), filepath.Dir(p.Launcher)} {
		syncDir(dir)
	}
	if unitOurs && run != nil {
		run("systemctl", "daemon-reload")
	}
	if err := errors.Join(failures...); err != nil {
		return false, fmt.Errorf("清理上次未完成安装残留失败：%w；请运行 nodes uninstall 尽力清理后重试", err)
	}
	if residuals := residualPaths([]string{p.App, p.Data, p.Unit, p.Launcher}); len(residuals) > 0 {
		return false, nil
	}
	return true, nil
}

func installFresh(p uninstallPaths, packageDir, arch string, m *Manager) (err error) {
	for _, path := range []string{p.App, p.Data, p.Unit, p.Launcher} {
		if err = plainPath(path, true); err != nil {
			return err
		}
	}
	if err = freshInstallPaths([]string{p.App, p.Data, p.Unit, p.Launcher}); err != nil {
		return err
	}
	core := filepath.Join(packageDir, "bin", "linux-"+arch, "sing-box")
	output, err := m.run(core, "version")
	if err != nil || !strings.HasPrefix(string(output), "sing-box version "+coreVersion+"\n") {
		return withTail("已下载的内核无法运行或版本不匹配，请确认系统/架构和文件完整性", output)
	}
	// 状态文件写到 p.Data（与真实管理器 dir 一致，测试可指向临时目录）。
	mm := *m
	mm.dir = p.Data
	var files, dirs []string
	unitWritten, committed := false, false
	var cleanupOnce sync.Once
	cleanup := func() error {
		var result error
		cleanupOnce.Do(func() {
			if committed {
				return
			}
			var failures []error
			for i := len(files) - 1; i >= 0; i-- {
				e := os.Remove(files[i])
				if e != nil && !os.IsNotExist(e) {
					failures = append(failures, e)
				} else {
					syncDir(filepath.Dir(files[i]))
				}
			}
			for i := len(dirs) - 1; i >= 0; i-- {
				failures = append(failures, os.Remove(dirs[i]))
				syncDir(filepath.Dir(dirs[i]))
			}
			if unitWritten {
				_, e := m.run("systemctl", "daemon-reload")
				failures = append(failures, e)
			}
			result = errors.Join(failures...)
		})
		return result
	}
	unregister := registerInterrupt(cleanup)
	defer unregister()
	defer func() {
		if committed {
			return
		}
		if cleanup() != nil {
			err = fmt.Errorf("%w；安装清理未全部完成，已保留无法安全删除的文件", err)
		}
	}()
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{{p.App, 0755}, {p.Data, 0700}} {
		if err = os.Mkdir(item.path, item.mode); err != nil {
			return friendlyError(err)
		}
		dirs = append(dirs, item.path)
		if err = os.Chmod(item.path, item.mode); err != nil {
			return friendlyError(err)
		}
		syncDir(filepath.Dir(item.path))
	}
	write := func(path string, data []byte, mode os.FileMode) error {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if e != nil {
			return friendlyError(e)
		}
		files = append(files, path)
		if e = f.Chmod(mode); e == nil {
			_, e = f.Write(data)
		}
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e != nil {
			return friendlyError(e)
		}
		if closeErr != nil {
			return friendlyError(closeErr)
		}
		return syncDir(filepath.Dir(path))
	}
	// 内核与管理程序流式复制，不整读内存。
	for _, name := range []string{"sing-box", "nodes"} {
		dst := filepath.Join(p.App, name)
		files = append(files, dst)
		if err = copyFileAtomic(filepath.Join(packageDir, "bin", "linux-"+arch, name), dst, 0755, ".nodes-*"); err != nil {
			return err
		}
		if err = checkInterrupted(); err != nil {
			return err
		}
	}
	unitWritten = true
	if err = write(p.Unit, []byte(serviceUnitFor(inContainer())), 0644); err != nil {
		return err
	}
	if err = write(p.Launcher, []byte(launcherBody), 0755); err != nil {
		return err
	}
	state := State{Schema: 1, Nodes: []Node{}}
	config, err := render(state, m.listen)
	if err != nil {
		return err
	}
	if err = write(filepath.Join(p.Data, "config.json"), config, 0600); err != nil {
		return err
	}
	files = append(files, filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, stateBackupName))
	if err = mm.writeState(state); err != nil {
		return err
	}
	files = append(files, filepath.Join(p.Data, "links.txt"))
	if err = mm.writeLinks(state); err != nil {
		return err
	}
	if err = checkInterrupted(); err != nil {
		return err
	}
	if output, err = m.run(filepath.Join(p.App, "sing-box"), "check", "-c", filepath.Join(p.Data, "config.json")); err != nil {
		return withTail("初始配置校验失败，已取消安装", output)
	}
	if err = write(filepath.Join(p.App, ".managed"), []byte(version+"\n"), 0600); err != nil {
		return err
	}
	files = append(files, filepath.Join(p.App, ".ownership.json"))
	if err = saveOwnership(p); err != nil {
		return err
	}
	if output, err = m.run("systemctl", "daemon-reload"); err != nil {
		return withTail("注册独立服务失败", output)
	}
	if err = checkInterrupted(); err != nil {
		return err
	}
	committed = true
	fmt.Println("安装完成：内核 Sing-box " + coreVersion + "，管理命令 sb。")
	return nil
}
