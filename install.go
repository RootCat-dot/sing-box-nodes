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

// verifyPackage 在 Go 层复核部署包 SHA256SUMS、管理程序 ELF 架构
// 与已下载内核的固定摘要，避免只靠 install.sh 校验时直接运行
// nodes install 可绕过。内核由 install.sh 安装时从官方发行版
// 下载并校验，这里再用内置摘要复核，缺失或不符直接取消。
func verifyPackage(packageDir, arch string) error {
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
		return errors.New("未找到已下载的 sing-box 内核，请通过 bash install.sh 安装（会自动下载并校验官方内核）")
	}
	if !info.Mode().IsRegular() {
		return errors.New("已下载的 sing-box 内核不是普通文件，已取消安装；请删除部署目录后重新运行 bash install.sh")
	}
	if err = verifyELF(core, arch); err != nil {
		return err
	}
	actual, e := digestFile(core)
	if e != nil || actual != coreBinarySHA256[arch] {
		return fmt.Errorf("sing-box 内核校验失败（与官方 %s 发行版不一致），已取消安装；请删除部署目录后重新运行 bash install.sh 下载", coreVersion)
	}
	return nil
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

// overwriteInstall 覆盖升级：替换管理程序、内核、unit、启动器与
// 版本标记，节点数据（state/links）原样保留，config 按现有 state
// 重新渲染并用新内核校验。失败时恢复被替换文件与服务状态。
// 不做旧版本兼容判断：state 格式不变，旧 unit 直接换新版。
func overwriteInstall(p uninstallPaths, packageDir, arch string, m *Manager) (err error) {
	for _, path := range []string{p.App, p.Data, p.Unit, p.Launcher} {
		if err = plainPath(path, true); err != nil {
			return err
		}
	}
	if !recognizableInstallation(p) {
		return errors.New("检测到无法识别的已有文件，未覆盖；请确认后手动删除再重新运行 bash install.sh")
	}
	mm := *m
	mm.dir = p.Data
	state := State{Schema: 1, Nodes: []Node{}}
	if _, e := os.Lstat(filepath.Join(p.Data, "state.json")); e == nil {
		if state, err = mm.loadWithRecovery(); err != nil {
			return fmt.Errorf("现有节点数据无法读取，未覆盖升级：%w", err)
		}
	}
	snapshot, err := captureFiles(
		filepath.Join(p.App, "nodes"), filepath.Join(p.App, "sing-box"),
		filepath.Join(p.App, ".managed"), filepath.Join(p.App, ".ownership.json"),
		p.Unit, p.Launcher, filepath.Join(p.Data, "config.json"))
	if err != nil {
		return err
	}
	wasActive, wasEnabled, _ := serviceFlags(m.run)
	committed := false
	defer func() {
		if committed {
			return
		}
		failures := []error{restoreFiles(snapshot)}
		m.run("systemctl", "daemon-reload")
		if wasActive {
			_, e := m.run("systemctl", "restart", unitName)
			failures = append(failures, e)
		}
		if errors.Join(failures...) != nil {
			err = fmt.Errorf("%w；自动恢复未全部成功，请检查服务状态（菜单 5）与日志（菜单 6）", err)
		} else {
			err = fmt.Errorf("%w；已恢复此前程序与配置，节点数据未动", err)
		}
	}()
	if wasActive {
		if output, e := m.run("systemctl", "stop", unitName); e != nil {
			return withTail("停止现有服务失败，未覆盖升级", output)
		}
	}
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{{p.App, 0755}, {p.Data, 0700}} {
		if e := os.Mkdir(item.path, item.mode); e != nil && !os.IsExist(e) {
			return friendlyError(e)
		}
	}
	for _, name := range []string{"sing-box", "nodes"} {
		if err = copyFileAtomic(filepath.Join(packageDir, "bin", "linux-"+arch, name),
			filepath.Join(p.App, name), 0755, ".nodes-*"); err != nil {
			return err
		}
	}
	if err = atomicWrite(p.Unit, []byte(serviceUnitFor(inContainer())), 0644); err != nil {
		return friendlyError(err)
	}
	if err = atomicWrite(p.Launcher, []byte(launcherBody), 0755); err != nil {
		return friendlyError(err)
	}
	config, err := render(state, m.listen)
	if err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(p.Data, "config.json"), config, 0600); err != nil {
		return friendlyError(err)
	}
	if _, e := os.Lstat(filepath.Join(p.Data, "state.json")); os.IsNotExist(e) {
		if err = mm.writeState(state); err != nil {
			return err
		}
	}
	if _, e := os.Lstat(filepath.Join(p.Data, "links.txt")); os.IsNotExist(e) {
		if err = mm.writeLinks(state); err != nil {
			return err
		}
	}
	if output, e := m.run(filepath.Join(p.App, "sing-box"), "check", "-c", filepath.Join(p.Data, "config.json")); e != nil {
		return withTail("新内核校验现有配置失败，未覆盖升级", output)
	}
	if err = atomicWrite(filepath.Join(p.App, ".managed"), []byte(version+"\n"), 0600); err != nil {
		return friendlyError(err)
	}
	if err = saveOwnership(p); err != nil {
		return err
	}
	if output, e := m.run("systemctl", "daemon-reload"); e != nil {
		return withTail("注册独立服务失败", output)
	}
	autostart := "disable"
	if wasEnabled {
		autostart = "enable"
	}
	m.run("systemctl", autostart, unitName)
	if wasActive {
		if output, e := m.run("systemctl", "restart", unitName); e != nil {
			return withTail("覆盖升级后重启服务失败", output)
		}
		if len(state.Nodes) > 0 {
			if err = m.waitStable(state.Nodes); err != nil {
				return err
			}
		}
	}
	committed = true
	fmt.Printf("覆盖升级完成：版本 %s，内核 Sing-box %s，节点已保留（%d 个）。\n", version, coreVersion, len(state.Nodes))
	return nil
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
