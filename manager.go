// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const appDir = "/opt/sing-box-nodes"
const dataDir = "/etc/sing-box-nodes"
const unitPath = "/etc/systemd/system/sing-box-nodes.service"
const unitName = "sing-box-nodes.service"
const launcherPath = "/usr/local/bin/sb"
const launcherBody = "#!/bin/sh\nexec /opt/sing-box-nodes/nodes \"$@\"\n"

const serviceUnit = `[Unit]
Description=Sing-box independent VLESS Reality and SS2022 nodes
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
DynamicUser=yes
LoadCredential=config.json:/etc/sing-box-nodes/config.json
ExecStartPre=/opt/sing-box-nodes/sing-box check -c ${CREDENTIALS_DIRECTORY}/config.json
ExecStart=/opt/sing-box-nodes/sing-box run -c ${CREDENTIALS_DIRECTORY}/config.json
Restart=on-failure
RestartSec=3
LimitNOFILE=65536
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
UMask=0077

[Install]
WantedBy=multi-user.target
`

type commandRunner func(string, ...string) ([]byte, error)

var systemctlOnce sync.Once
var systemctlResolved string
var systemctlErr error

// systemctl 只从系统固定目录解析一次并校验为可执行普通文件，
// 避免 root 进程按 PATH 查找时被污染的 PATH 劫持。
func systemctlPath() (string, error) {
	systemctlOnce.Do(func() {
		for _, candidate := range []string{"/usr/bin/systemctl", "/bin/systemctl"} {
			info, err := os.Lstat(candidate)
			if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
				systemctlResolved = candidate
				return
			}
		}
		systemctlErr = errors.New("未找到可执行的 systemctl（已检查 /usr/bin/systemctl 与 /bin/systemctl），需要使用 systemd 的 Debian 11+ / Ubuntu 22.04+ 系统")
	})
	return systemctlResolved, systemctlErr
}

func command(name string, args ...string) ([]byte, error) {
	if name == "systemctl" {
		resolved, err := systemctlPath()
		if err != nil {
			return nil, err
		}
		name = resolved
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type Manager struct {
	dir, core, listen string
	run               commandRunner
	pause             func()
}

func realManager() *Manager {
	return &Manager{dir: dataDir, core: appDir + "/sing-box", listen: listenAddress(), run: command, pause: func() { time.Sleep(1200 * time.Millisecond) }}
}
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".nodes-*")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temp, path)
}
func (m *Manager) load() (State, error) {
	s := State{}
	file, err := os.Open(filepath.Join(m.dir, "state.json"))
	if os.IsNotExist(err) {
		if _, e := os.Lstat(filepath.Join(m.dir, "config.json")); !os.IsNotExist(e) {
			return s, errors.New("节点状态文件缺失，已停止操作以保护现有配置")
		}
		return State{Schema: 1, Nodes: []Node{}}, nil
	}
	if err != nil {
		return s, err
	}
	defer file.Close()
	// 限制读取大小并拒绝未知字段与尾随数据，防止损坏或被篡改的
	// 状态文件造成内存耗尽或被静默误读。
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 {
		return s, errors.New("状态文件不完整或损坏，已停止操作以保护现有节点")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&s); err != nil || s.Nodes == nil {
		return s, errors.New("状态文件不完整或损坏，已停止操作以保护现有节点")
	}
	if decoder.More() {
		return s, errors.New("状态文件不完整或损坏，已停止操作以保护现有节点")
	}
	return s, validateState(s)
}
func (m *Manager) writeState(s State) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(m.dir, "state.json"), data, 0600)
}
func (m *Manager) writeLinks(s State) error {
	var out strings.Builder
	for _, n := range s.Nodes {
		out.WriteString(n.Name + "\n" + share(n) + "\n\n")
	}
	return atomicWrite(filepath.Join(m.dir, "links.txt"), []byte(out.String()), 0600)
}
func (m *Manager) apply(next State) error {
	_, err := m.load()
	if err != nil {
		return err
	}
	config, err := render(next, m.listen)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	check, err := os.CreateTemp(m.dir, ".validate-*.json")
	if err != nil {
		return err
	}
	checkPath := check.Name()
	defer os.Remove(checkPath)
	if _, err = check.Write(config); err == nil {
		err = check.Close()
	} else {
		check.Close()
	}
	if err != nil {
		return err
	}
	if _, err = m.run(m.core, "check", "-c", checkPath); err != nil {
		return errors.New("内核配置校验失败，现有节点未变更")
	}
	previous, err := captureFiles(filepath.Join(m.dir, "config.json"), filepath.Join(m.dir, "state.json"), filepath.Join(m.dir, "links.txt"))
	if err != nil {
		return err
	}
	wasActive, wasEnabled, err := serviceFlags(m.run)
	if err != nil {
		return err
	}
	configPath := filepath.Join(m.dir, "config.json")
	if err = atomicWrite(configPath, config, 0600); err != nil {
		return err
	}
	restore := func(cause error) error {
		errFiles := restoreFiles(previous)
		action := "stop"
		if wasActive && errFiles == nil {
			action = "restart"
		}
		_, errRestart := m.run("systemctl", action, unitName)
		autostart := "disable"
		if wasEnabled && errFiles == nil {
			autostart = "enable"
		}
		_, errAutostart := m.run("systemctl", autostart, unitName)
		if errFiles != nil || errRestart != nil || errAutostart != nil {
			return fmt.Errorf("%w；自动恢复未全部成功，请检查 sb status", cause)
		}
		return fmt.Errorf("%w；已恢复此前节点配置", cause)
	}
	if len(next.Nodes) == 0 {
		if _, err = m.run("systemctl", "stop", unitName); err != nil {
			return restore(errors.New("停止节点服务失败"))
		}
	} else {
		if _, err = m.run("systemctl", "restart", unitName); err != nil {
			return restore(errors.New("节点服务启动失败"))
		}
		if m.pause != nil {
			m.pause()
		}
		if _, err = m.run("systemctl", "is-active", "--quiet", unitName); err != nil {
			return restore(errors.New("节点服务未正常运行"))
		}
	}
	if err = m.writeState(next); err != nil {
		return restore(errors.New("保存节点状态失败"))
	}
	if err = m.writeLinks(next); err != nil {
		return restore(errors.New("保存节点链接失败"))
	}
	if len(next.Nodes) > 0 {
		if _, err = m.run("systemctl", "enable", unitName); err != nil {
			return restore(errors.New("设置开机启动失败"))
		}
	} else {
		if _, err = m.run("systemctl", "disable", unitName); err != nil {
			return restore(errors.New("取消空服务开机启动失败"))
		}
	}
	return nil
}

func install(packageDir string, upgradeOnly bool) error {
	if os.Geteuid() != 0 {
		return errors.New("请使用 root 运行 bash install.sh")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("需要使用 systemd 的 Debian 11+ / Ubuntu 22.04+ 系统")
	}
	versionOutput, err := command("systemctl", "--version")
	var systemdVersion int
	if err != nil {
		return errors.New("无法检测 systemd")
	}
	fmt.Sscanf(string(versionOutput), "systemd %d", &systemdVersion)
	if systemdVersion < 247 {
		return errors.New("systemd 版本需为 247 或以上")
	}
	if found, e := exec.LookPath("sb"); e == nil && found != launcherPath {
		return fmt.Errorf("已有 sb 命令，未覆盖：%s", found)
	}
	arch, err := architecture()
	if err != nil {
		return err
	}
	// 安装与升级共用同一入口校验，直接运行 nodes install 也无法绕过。
	if err = verifyPackage(packageDir, arch); err != nil {
		return err
	}
	marker := filepath.Join(appDir, ".managed")
	if _, e := os.Lstat(marker); e == nil {
		return upgradeInstallation(installedPaths(), packageDir, arch, realManager())
	} else if !os.IsNotExist(e) {
		return e
	}
	if upgradeOnly {
		return errors.New("未发现可升级安装；全新部署请运行 bash install.sh")
	}
	return installFresh(installedPaths(), packageDir, arch, realManager())
}

func freshInstallPaths(paths []string) error {
	for _, file := range paths {
		if _, err := os.Lstat(file); err == nil {
			return fmt.Errorf("检测到无法识别的已有文件，已保留，未覆盖：%s", file)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
