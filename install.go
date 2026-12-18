package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// verifyPackage 在 Go 层复核部署包 SHA256SUMS 并校验随包二进制的
// ELF 架构，避免只靠 install.sh 校验时直接运行 nodes install 可绕过，
// 或传错架构包把管理程序换成不可执行文件。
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
	for _, name := range []string{"bin/linux-" + arch + "/sing-box", "bin/linux-" + arch + "/nodes"} {
		if wanted[name] == "" {
			return fmt.Errorf("部署包摘要清单缺少 %s，已取消安装", name)
		}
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
	for _, name := range []string{"sing-box", "nodes"} {
		if err = verifyELF(filepath.Join(packageDir, "bin", "linux-"+arch, name), arch); err != nil {
			return err
		}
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
		return errors.New("随包内核无法运行或版本不匹配，请确认系统/架构和文件完整性")
	}
	var files, dirs []string
	unitWritten, committed := false, false
	defer func() {
		if committed {
			return
		}
		var failures []error
		for i := len(files) - 1; i >= 0; i-- {
			e := os.Remove(files[i])
			if e != nil && !os.IsNotExist(e) {
				failures = append(failures, e)
			}
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			failures = append(failures, os.Remove(dirs[i]))
		}
		if unitWritten {
			_, e := m.run("systemctl", "daemon-reload")
			failures = append(failures, e)
		}
		if errors.Join(failures...) != nil {
			err = fmt.Errorf("%w；安装清理未全部完成，已保留无法安全删除的文件", err)
		}
	}()
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{{p.App, 0755}, {p.Data, 0700}} {
		if err = os.Mkdir(item.path, item.mode); err != nil {
			return err
		}
		dirs = append(dirs, item.path)
	}
	write := func(path string, data []byte, mode os.FileMode) error {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if e != nil {
			return e
		}
		files = append(files, path)
		if _, e = f.Write(data); e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e != nil {
			return e
		}
		return closeErr
	}
	for _, name := range []string{"sing-box", "nodes"} {
		data, e := os.ReadFile(filepath.Join(packageDir, "bin", "linux-"+arch, name))
		if e != nil {
			return e
		}
		if err = write(filepath.Join(p.App, name), data, 0755); err != nil {
			return err
		}
	}
	if err = write(p.Unit, []byte(serviceUnit), 0644); err != nil {
		return err
	}
	unitWritten = true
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
	if err = m.writeState(state); err != nil {
		return err
	}
	files = append(files, filepath.Join(p.Data, "state.json"))
	if err = m.writeLinks(state); err != nil {
		return err
	}
	files = append(files, filepath.Join(p.Data, "links.txt"))
	if _, err = m.run(filepath.Join(p.App, "sing-box"), "check", "-c", filepath.Join(p.Data, "config.json")); err != nil {
		return errors.New("初始配置校验失败，已取消安装")
	}
	if err = write(filepath.Join(p.App, ".managed"), []byte(version+"\n"), 0600); err != nil {
		return err
	}
	if err = saveOwnership(p); err != nil {
		return err
	}
	files = append(files, filepath.Join(p.App, ".ownership.json"))
	if _, err = m.run("systemctl", "daemon-reload"); err != nil {
		return errors.New("注册独立服务失败")
	}
	committed = true
	fmt.Println("安装完成：内核 Sing-box " + coreVersion + "，管理命令 sb。")
	return nil
}
