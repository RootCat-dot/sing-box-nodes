// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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

// 数据目录内的固定文件名。state.json.bak 是每次成功写入 state 后
// 保留的同内容备份，state.json 损坏时自动恢复；.pending.json 是
// apply 事务的意图记录，崩溃/断电后启动对账据此收敛 config/state。
const (
	stateBackupName = "state.json.bak"
	pendingName     = ".pending.json"
)

// serviceUnit 是非容器环境的加固版服务单元。ProtectSystem、
// ProtectHome、PrivateTmp 需要 mount namespace，LXC/OpenVZ 等
// 容器不允许，systemd 会报 "Failed to set up mount namespacing"
// 导致服务起不来；容器内改用 serviceUnitFor(true) 去掉这三项，
// 其余加固保留。
//
// 不用 DynamicUser+LoadCredential：Debian 11 的 systemd 247 上
// LoadCredential 与 ProtectSystem=strict 组合会因 credentials
// 目录不在 mount namespace 内报 226/NAMESPACE，KVM 非容器也
// 起不来（台湾机实测）。改为 root 直接读配置：config.json 为
// 0600、所在目录 0700，其他用户无权读取；进程虽为 root，
// CapabilityBoundingSet 只保留 CAP_NET_BIND_SERVICE，
// ProtectSystem=strict 使整个文件系统只读，NoNewPrivileges
// 阻止提权，实际权限面不大于动态用户方案且各版本 systemd
// 行为一致。AmbientCapabilities 对 root 无意义，一并去掉。
//
// StartLimit 防止配置错误时无限重启刷日志（60 秒内失败 5 次后
// 停在 failed，菜单重启会先 reset-failed）；LogRateLimit 防止
// 端口扫描等异常流量刷爆 journal。
const serviceUnit = `[Unit]
Description=Sing-box independent VLESS Reality and SS2022 nodes
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
ExecStartPre=/opt/sing-box-nodes/sing-box check -c /etc/sing-box-nodes/config.json
ExecStart=/opt/sing-box-nodes/sing-box run -c /etc/sing-box-nodes/config.json
Restart=on-failure
RestartSec=3
LimitNOFILE=65536
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
UMask=0077
LogRateLimitIntervalSec=30
LogRateLimitBurst=1000

[Install]
WantedBy=multi-user.target
`

// preLimitServiceUnit 是加 StartLimit/LogRateLimit 之前的 unit
// （1.0.9 早期构建），仅用于识别旧安装：升级时自动重写为新版
// 并重启，卸载时仍认作本工具文件。
const preLimitServiceUnit = `[Unit]
Description=Sing-box independent VLESS Reality and SS2022 nodes
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStartPre=/opt/sing-box-nodes/sing-box check -c /etc/sing-box-nodes/config.json
ExecStart=/opt/sing-box-nodes/sing-box run -c /etc/sing-box-nodes/config.json
Restart=on-failure
RestartSec=3
LimitNOFILE=65536
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
UMask=0077

[Install]
WantedBy=multi-user.target
`

// legacyServiceUnit 是 1.0.8 及更早版本的 unit（DynamicUser+
// LoadCredential），在 Debian 11 上会 226/NAMESPACE 起不来。
// 仅用于识别旧安装。
const legacyServiceUnit = `[Unit]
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

// namespaceHardening 是需要 mount namespace 的三行加固选项，
// 容器版 unit 只去掉这三行，其余内容与加固版完全一致。
const namespaceHardening = "ProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\n"

func serviceUnitFor(container bool) string {
	if !container {
		return serviceUnit
	}
	return strings.Replace(serviceUnit, namespaceHardening, "", 1)
}

// recognizedServiceUnit 判断现有 unit 是否为本工具写出的任一版本
// （新版/加限流前/旧版 LoadCredential，各含加固与容器两种）。
// 用户按提示手动删掉三行加固选项后，内容正好等于对应容器版，
// 升级/卸载仍应识别为本工具的安装。
func recognizedServiceUnit(unit string) bool {
	for _, base := range []string{serviceUnit, preLimitServiceUnit, legacyServiceUnit} {
		if unit == base || unit == strings.Replace(base, namespaceHardening, "", 1) {
			return true
		}
	}
	return false
}

// inContainer 检测当前是否运行在容器内，测试可替换。
var inContainer = detectContainer

// detectContainer 以 systemd-detect-virt --container 为准（覆盖
// lxc、docker、openvz、podman、systemd-nspawn 等），工具缺失时
// 退回 /proc/1/environ 的 container= 标记与容器运行时标志文件。
// 只从系统固定目录执行，避免 root 进程被污染的 PATH 劫持。
func detectContainer() bool {
	for _, candidate := range []string{"/usr/bin/systemd-detect-virt", "/bin/systemd-detect-virt"} {
		info, err := os.Lstat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		output, err := exec.CommandContext(ctx, candidate, "--container").Output()
		cancel()
		if err == nil {
			return strings.TrimSpace(string(output)) != "none"
		}
		// 退出码非 0 表示不在容器内（输出 none），可直接采信。
		if strings.TrimSpace(string(output)) == "none" {
			return false
		}
		break
	}
	if data, err := os.ReadFile("/proc/1/environ"); err == nil {
		for _, entry := range strings.Split(string(data), "\x00") {
			if strings.HasPrefix(entry, "container=") && len(entry) > len("container=") {
				return true
			}
		}
	}
	for _, marker := range []string{"/run/.containerenv", "/.dockerenv"} {
		if _, err := os.Lstat(marker); err == nil {
			return true
		}
	}
	return false
}

type commandRunner func(string, ...string) ([]byte, error)

// fixedToolPath 只从系统固定目录解析系统工具并校验为可执行普通
// 文件，避免 root 进程按 PATH 查找时被污染的 PATH 劫持。
func fixedToolPath(name string) (string, error) {
	for _, candidate := range []string{"/usr/bin/" + name, "/bin/" + name} {
		info, err := os.Lstat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到可执行的 %s（已检查 /usr/bin/%s 与 /bin/%s），需要使用 systemd 的 Debian 11+ / Ubuntu 22.04+ 系统", name, name, name)
}

var systemctlOnce sync.Once
var systemctlResolved string
var systemctlErr error

func systemctlPath() (string, error) {
	systemctlOnce.Do(func() { systemctlResolved, systemctlErr = fixedToolPath("systemctl") })
	return systemctlResolved, systemctlErr
}

var journalctlOnce sync.Once
var journalctlResolved string
var journalctlErr error

func journalctlPath() (string, error) {
	journalctlOnce.Do(func() { journalctlResolved, journalctlErr = fixedToolPath("journalctl") })
	return journalctlResolved, journalctlErr
}

func command(name string, args ...string) ([]byte, error) {
	switch name {
	case "systemctl":
		resolved, err := systemctlPath()
		if err != nil {
			return nil, err
		}
		name = resolved
	case "journalctl":
		resolved, err := journalctlPath()
		if err != nil {
			return nil, err
		}
		name = resolved
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// outputTail 取命令输出尾部（最多 20 行 / 4KB），附在错误信息里
// 帮助定位 check/启动失败原因，不把整段日志刷屏。
func outputTail(output []byte) string {
	text := strings.TrimRight(string(output), " \t\r\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	text = strings.Join(lines, "\n")
	if len(text) > 4096 {
		text = text[len(text)-4096:]
	}
	return text
}

func withTail(message string, output []byte) error {
	if tail := outputTail(output); tail != "" {
		return fmt.Errorf("%s\n%s", message, tail)
	}
	return errors.New(message)
}

const logHint = "查看日志：菜单 6，或运行 journalctl -u sing-box-nodes -n 50 --no-pager"

type Manager struct {
	dir, core, listen string
	run               commandRunner
	// probe 在服务启动后逐个 dial 节点端口确认真的在监听；
	// portAvailable 在 apply 前复测新端口占用。真实管理器都设置，
	// 单元测试未设置时跳过（用假 systemctl 时没有真实监听）。
	probe         func([]Node) error
	portAvailable func(int, bool) bool
	pollInterval  time.Duration
	pollAttempts  int
}

func realManager() *Manager {
	m := &Manager{
		dir: dataDir, core: appDir + "/sing-box", listen: listenAddress(),
		run: command, portAvailable: portFree,
		pollInterval: 300 * time.Millisecond, pollAttempts: 34,
	}
	m.probe = func(nodes []Node) error { return probeNodePorts(m.listen, nodes) }
	return m
}

// probeNodePorts 本地 dial 每个节点端口。监听 :: 时 dial ::1，
// 监听 0.0.0.0 时 dial 127.0.0.1；SS2022 的 TCP 监听同样可测。
func probeNodePorts(listen string, nodes []Node) error {
	host := "127.0.0.1"
	if listen == "::" {
		host = "::1"
	}
	for _, node := range nodes {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(node.Port)), 800*time.Millisecond)
		if err != nil {
			return fmt.Errorf("节点端口 %d 尚无监听", node.Port)
		}
		conn.Close()
	}
	return nil
}

// friendlyError 把常见系统错误（磁盘满、权限、只读文件系统等）
// 译成中文提示，保留原始错误链。
func friendlyError(err error) error {
	if err == nil {
		return nil
	}
	if message, ok := friendlyErrno(err); ok {
		return fmt.Errorf("%s（%w）", message, err)
	}
	return err
}

// syncDir fsync 父目录，使 rename/删除在断电后不丢失。
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return friendlyError(err)
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return friendlyError(syncErr)
	}
	return friendlyError(closeErr)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".nodes-*")
	if err != nil {
		return friendlyError(err)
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
		return friendlyError(err)
	}
	if err = os.Rename(temp, path); err != nil {
		return friendlyError(err)
	}
	return syncDir(filepath.Dir(path))
}

// copyFileAtomic 流式复制文件并原子替换目标（内核/管理程序不整读
// 内存，小内存 NAT 机也不会 OOM）。pattern 决定临时文件名前缀，
// 残留时 cleanupOwnTemps 能识别清理。
func copyFileAtomic(src, dst string, mode os.FileMode, pattern string) error {
	in, err := os.Open(src)
	if err != nil {
		return friendlyError(err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("源文件不是普通文件：%s", src)
	}
	f, err := os.CreateTemp(filepath.Dir(dst), pattern)
	if err != nil {
		return friendlyError(err)
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = f.Chmod(mode); err == nil {
		_, err = io.Copy(f, in)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return friendlyError(err)
	}
	if err = os.Rename(temp, dst); err != nil {
		return friendlyError(err)
	}
	return syncDir(filepath.Dir(dst))
}

// ownTempName 判断文件名是否为本工具的已知临时文件模式。
func ownTempName(name string) bool {
	return (strings.HasPrefix(name, ".validate-") && strings.HasSuffix(name, ".json")) ||
		strings.HasPrefix(name, ".nodes-") ||
		strings.HasPrefix(name, ".sing-box.new-")
}

// cleanupOwnTemps 清理已知模式的自有临时文件残留（kill -9/断电
// 时 defer 删除来不及执行）。升级换内核时旧内核暂存为
// .sing-box.old：若新内核还没就位 sing-box 缺失，先把旧的恢复
// 回来；两者都在则删暂存。未知文件不动，由调用方报错指明。
func cleanupOwnTemps(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return friendlyError(err)
	}
	var failures []error
	changed := false
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		if name == ".sing-box.old" {
			if _, e := os.Lstat(filepath.Join(dir, "sing-box")); os.IsNotExist(e) {
				if e = os.Rename(path, filepath.Join(dir, "sing-box")); e != nil {
					failures = append(failures, friendlyError(e))
				} else {
					fmt.Println("检测到上次换内核中断，已恢复原内核。")
					changed = true
				}
				continue
			}
			if e := os.Remove(path); e != nil {
				failures = append(failures, friendlyError(e))
			} else {
				changed = true
			}
			continue
		}
		if !ownTempName(name) {
			continue
		}
		info, e := entry.Info()
		if e != nil {
			// 符号链接 Info 跟随目标失败时仍可删链接本身。
			if _, le := os.Lstat(path); le == nil {
				if re := os.Remove(path); re == nil {
					changed = true
					continue
				}
			}
			failures = append(failures, friendlyError(e))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if e = os.Remove(path); e != nil {
			failures = append(failures, friendlyError(e))
		} else {
			changed = true
		}
	}
	if changed {
		failures = append(failures, syncDir(dir))
	}
	return errors.Join(failures...)
}

// fixPermissions 校验并修复数据目录 0700、敏感文件 0600 的权限
// 漂移（私钥长期可读的风险）。符号链接/非普通文件直接报错。
func fixPermissions(dir string) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return friendlyError(err)
	}
	if !info.IsDir() {
		return fmt.Errorf("数据路径不是目录：%s", dir)
	}
	changed := false
	if info.Mode().Perm() != 0700 {
		if err = os.Chmod(dir, 0700); err != nil {
			return friendlyError(err)
		}
		changed = true
	}
	for _, name := range []string{"config.json", "state.json", "links.txt", stateBackupName, pendingName} {
		path := filepath.Join(dir, name)
		fileInfo, e := os.Lstat(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return friendlyError(e)
		}
		if !fileInfo.Mode().IsRegular() {
			return fmt.Errorf("数据文件类型异常，未修改：%s", path)
		}
		if fileInfo.Mode().Perm() != 0600 {
			if e = os.Chmod(path, 0600); e != nil {
				return friendlyError(e)
			}
			changed = true
		}
	}
	if changed {
		fmt.Println("已修复数据目录/文件权限（目录 0700，含密钥文件 0600）。")
	}
	return nil
}

func readLimited(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("文件过大")
	}
	return data, nil
}

// parseState 严格解析状态：限制大小、拒绝未知字段与尾随数据，
// 防止损坏或被篡改的状态文件造成内存耗尽或被静默误读。
func parseState(data []byte) (State, error) {
	s := State{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil || s.Nodes == nil {
		return s, errors.New("状态文件不完整或损坏")
	}
	if decoder.More() {
		return s, errors.New("状态文件不完整或损坏")
	}
	return s, validateState(s)
}

func equalState(a, b State) bool {
	rawA, errA := json.Marshal(a)
	rawB, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(rawA, rawB)
}

// load 读取节点状态：state.json 缺失/损坏时自动从 state.json.bak
// 恢复并提示；随后对账未完成的 apply 意图（.pending.json），
// 使 config/state/运行进程收敛到同一状态。
func (m *Manager) load() (State, error) {
	s, err := m.loadWithRecovery()
	if err != nil {
		return s, err
	}
	return m.reconcilePending(s)
}

func (m *Manager) loadWithRecovery() (State, error) {
	empty := State{Schema: 1, Nodes: []Node{}}
	statePath := filepath.Join(m.dir, "state.json")
	data, err := readLimited(statePath, 1024*1024)
	if err == nil {
		if s, parseErr := parseState(data); parseErr == nil {
			return s, nil
		}
		// 损坏：尝试备份恢复，恢复成功继续正常工作。
		if s, ok := m.restoreFromBackup(); ok {
			fmt.Printf("节点状态文件损坏，已从备份 %s 自动恢复（%d 个节点），请核对节点链接。\n", stateBackupName, len(s.Nodes))
			return s, nil
		}
		return empty, fmt.Errorf("状态文件不完整或损坏，且备份 %s 不可用，已停止操作以保护现有节点；原文件保留在 %s", stateBackupName, statePath)
	}
	if !os.IsNotExist(err) {
		return empty, friendlyError(err)
	}
	// state.json 缺失：有备份先恢复；无备份但 config 还在则拒绝
	// 静默覆盖；两者都无视为全新空状态。
	if s, ok := m.restoreFromBackup(); ok {
		fmt.Printf("节点状态文件缺失，已从备份 %s 自动恢复（%d 个节点），请核对节点链接。\n", stateBackupName, len(s.Nodes))
		return s, nil
	}
	if _, e := os.Lstat(filepath.Join(m.dir, "config.json")); !os.IsNotExist(e) {
		return empty, errors.New("节点状态文件缺失且无可用备份，已停止操作以保护现有配置")
	}
	return empty, nil
}

func (m *Manager) restoreFromBackup() (State, bool) {
	data, err := readLimited(filepath.Join(m.dir, stateBackupName), 1024*1024)
	if err != nil {
		return State{}, false
	}
	s, err := parseState(data)
	if err != nil {
		return State{}, false
	}
	if err = atomicWrite(filepath.Join(m.dir, "state.json"), data, 0600); err != nil {
		return State{}, false
	}
	return s, true
}

// reconcilePending 对账中断的 apply：pending 与当前 state 一致
// 说明事务已提交（config/state 已写），补齐 config/links/备份并
// 让运行进程加载新配置；不一致说明未提交，把 config 还原为
// 当前 state 的渲染。手动停用的服务保持停用，不擅自拉起。
func (m *Manager) reconcilePending(s State) (State, error) {
	pendingPath := filepath.Join(m.dir, pendingName)
	data, err := readLimited(pendingPath, 1024*1024)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, friendlyError(err)
	}
	pending, err := parseState(data)
	if err != nil {
		return s, fmt.Errorf("未完成操作记录 %s 损坏，已停止操作；确认节点状态无误后可手动删除该文件重试", pendingPath)
	}
	fmt.Println("检测到上次操作中断，正在恢复一致状态…")
	rendered, err := render(s, m.listen)
	if err != nil {
		return s, err
	}
	committed := equalState(pending, s)
	configPath := filepath.Join(m.dir, "config.json")
	if current, e := os.ReadFile(configPath); e != nil || !bytes.Equal(current, rendered) {
		if e = atomicWrite(configPath, rendered, 0600); e != nil {
			return s, e
		}
	}
	if err = m.writeLinks(s); err != nil {
		return s, err
	}
	if committed {
		if err = m.writeStateBackup(s); err != nil {
			return s, err
		}
	}
	if m.run != nil {
		m.convergeService(s, committed)
	}
	if err = os.Remove(pendingPath); err != nil && !os.IsNotExist(err) {
		return s, friendlyError(err)
	}
	if err = syncDir(m.dir); err != nil {
		return s, err
	}
	if committed {
		fmt.Println("已恢复一致状态，中断的操作已生效。")
	} else {
		fmt.Println("已恢复一致状态，中断的操作未生效，节点保持此前状态。")
	}
	return s, nil
}

// convergeService 在对账后让运行进程与已提交状态一致。失败只
// 警告不阻断：文件已一致，服务问题可从状态/日志/菜单处理，
// 避免每次 load 都重试重启。
func (m *Manager) convergeService(s State, committed bool) {
	if !committed {
		// 未提交时重启从未发生，运行进程仍是旧配置，无需动作。
		return
	}
	activeState, _, err := serviceState(m.run)
	if err != nil {
		fmt.Println("警告：无法确认服务状态（" + err.Error() + "），请查看服务状态。")
		return
	}
	if len(s.Nodes) == 0 {
		if activeState == "active" || activeState == "failed" {
			if _, e := m.run("systemctl", "stop", unitName); e != nil {
				fmt.Println("警告：停止空节点服务失败，请手动运行 systemctl stop " + unitName)
			}
		}
		m.run("systemctl", "disable", unitName)
		return
	}
	switch activeState {
	case "active", "failed":
		if _, e := m.run("systemctl", "restart", unitName); e != nil {
			fmt.Println("警告：恢复后重启服务失败。" + logHint)
			return
		}
		if e := m.waitStable(s.Nodes); e != nil {
			fmt.Println("警告：" + e.Error())
		}
	case "inactive":
		fmt.Println("服务当前未运行（保持停用）；需要启动请用菜单 8 启动/停止服务。")
	}
}

func (m *Manager) writeStateBackup(s State) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(m.dir, stateBackupName), data, 0600)
}

// writeState 写 state.json 并同步保留同内容备份 state.json.bak，
// 供 state.json 损坏时自动恢复。
func (m *Manager) writeState(s State) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(m.dir, "state.json"), data, 0600); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(m.dir, stateBackupName), data, 0600)
}
func (m *Manager) writeLinks(s State) error {
	var out strings.Builder
	for _, n := range s.Nodes {
		out.WriteString(n.Name + "\n" + share(n) + "\n\n")
	}
	return atomicWrite(filepath.Join(m.dir, "links.txt"), []byte(out.String()), 0600)
}

// waitStable 轮询确认服务稳定运行：is-active 为 active 且本地
// dial 每个节点端口成功，连续两次都满足才报成功，避免服务
// 刚起就崩仍报成功给链接。
func (m *Manager) waitStable(nodes []Node) error {
	attempts := m.pollAttempts
	if attempts <= 0 {
		attempts = 3
	}
	stable := 0
	lastState := ""
	var probeErr error
	deadline := time.Now().Add(15 * time.Second)
	for i := 0; i < attempts; i++ {
		if m.pollInterval > 0 && i > 0 && time.Now().After(deadline) {
			break
		}
		if i > 0 && m.pollInterval > 0 {
			time.Sleep(m.pollInterval)
		}
		output, err := m.run("systemctl", "is-active", unitName)
		lastState = strings.TrimSpace(string(output))
		if lastState == "active" && err == nil {
			probeErr = nil
			if m.probe != nil {
				probeErr = m.probe(nodes)
			}
			if probeErr == nil {
				stable++
				if stable >= 2 {
					return nil
				}
				continue
			}
		}
		stable = 0
	}
	if probeErr != nil {
		return fmt.Errorf("节点服务未稳定运行（%s）。%s", probeErr.Error(), logHint)
	}
	if lastState == "" {
		lastState = "未知"
	}
	return fmt.Errorf("节点服务未稳定运行（状态 %s）。%s", lastState, logHint)
}

// startService 显式启动并设开机自启（菜单操作，用户明确意图）。
func (m *Manager) startService(s State) error {
	if len(s.Nodes) == 0 {
		return errors.New("没有节点，无需启动服务")
	}
	m.run("systemctl", "reset-failed", unitName)
	if output, err := m.run("systemctl", "start", unitName); err != nil {
		return withTail("启动节点服务失败。"+logHint, output)
	}
	if err := m.waitStable(s.Nodes); err != nil {
		return err
	}
	if output, err := m.run("systemctl", "enable", unitName); err != nil {
		return withTail("服务已启动，但设置开机自启失败", output)
	}
	return nil
}

// stopService 显式停止并取消开机自启，校验进程确实退出。
func (m *Manager) stopService() error {
	if output, err := m.run("systemctl", "stop", unitName); err != nil {
		return withTail("停止节点服务失败。"+logHint, output)
	}
	output, _ := m.run("systemctl", "is-active", unitName)
	if state := strings.TrimSpace(string(output)); state == "active" || state == "activating" {
		return fmt.Errorf("服务仍在运行（状态 %s），停止未完成；可运行 systemctl kill %s 后重试", state, unitName)
	}
	if output, err := m.run("systemctl", "disable", unitName); err != nil {
		return withTail("服务已停止，但取消开机自启失败", output)
	}
	return nil
}

// restartService 显式重启（不改变自启状态），轮询确认稳定。
func (m *Manager) restartService(s State) error {
	if len(s.Nodes) == 0 {
		return errors.New("没有节点，无需重启服务")
	}
	m.run("systemctl", "reset-failed", unitName)
	if output, err := m.run("systemctl", "restart", unitName); err != nil {
		return withTail("重启节点服务失败。"+logHint, output)
	}
	return m.waitStable(s.Nodes)
}

// logs 返回最近 50 行服务日志（固定路径 journalctl 防劫持）。
func (m *Manager) logs() (string, error) {
	output, err := m.run("journalctl", "-u", "sing-box-nodes", "-n", "50", "--no-pager")
	if err != nil {
		if len(output) > 0 {
			return string(output), errors.New("读取服务日志失败")
		}
		return "", errors.New("读取服务日志失败，请确认 journalctl 可用")
	}
	if strings.TrimSpace(string(output)) == "" {
		return "（暂无日志）\n", nil
	}
	return string(output), nil
}

// apply 把 next 状态事务化生效：先写 pending 意图，再写
// config/state/links，最后才动服务；任一步失败或收到中断信号
// 都回滚文件与服务状态，崩溃/断电则由下次 load 对账收敛。
// 原本手动停用（有节点但 inactive）或取消自启时保持原状，
// 不擅自恢复；首次创建（此前无节点）才自动启动+自启。
func (m *Manager) apply(next State) error {
	if err := cleanupOwnTemps(m.dir); err != nil {
		return err
	}
	previous, err := m.load()
	if err != nil {
		return err
	}
	config, err := render(next, m.listen)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(m.dir, 0700); err != nil {
		return friendlyError(err)
	}
	if err = fixPermissions(m.dir); err != nil {
		return err
	}
	// config 与 state 漂移提示：手改 config 将被按状态覆盖。
	if renderedPrevious, e := render(previous, m.listen); e == nil {
		if current, e := os.ReadFile(filepath.Join(m.dir, "config.json")); e == nil {
			if !bytes.Equal(current, renderedPrevious) {
				fmt.Println("提示：config.json 与节点状态不一致（可能被手动修改），本次操作将按节点状态覆盖 config.json。")
			}
		} else if os.IsNotExist(e) && len(previous.Nodes) > 0 {
			fmt.Println("提示：config.json 缺失，本次操作将按节点状态重新生成。")
		}
	}
	// apply 前复测新端口占用，堵住输入检测与生效之间的竞态。
	if m.portAvailable != nil {
		existing := map[int]bool{}
		for _, node := range previous.Nodes {
			existing[node.Port] = true
		}
		for _, node := range next.Nodes {
			if existing[node.Port] {
				continue
			}
			if !m.portAvailable(node.Port, node.Protocol == "ss2022") {
				return fmt.Errorf("端口 %d 已被占用或无法绑定，未修改现有节点；请换一个端口重试", node.Port)
			}
		}
	}
	check, err := os.CreateTemp(m.dir, ".validate-*.json")
	if err != nil {
		return friendlyError(err)
	}
	checkPath := check.Name()
	defer os.Remove(checkPath)
	if _, err = check.Write(config); err == nil {
		err = check.Close()
	} else {
		check.Close()
	}
	if err != nil {
		return friendlyError(err)
	}
	if output, err := m.run(m.core, "check", "-c", checkPath); err != nil {
		return withTail("内核配置校验失败，现有节点未变更", output)
	}
	snapshot, err := captureFiles(
		filepath.Join(m.dir, "config.json"),
		filepath.Join(m.dir, "state.json"),
		filepath.Join(m.dir, "links.txt"),
		filepath.Join(m.dir, stateBackupName),
		filepath.Join(m.dir, pendingName),
	)
	if err != nil {
		return err
	}
	activeState, enabledState, err := serviceState(m.run)
	if err != nil {
		return err
	}
	wasActive := activeState == "active"
	wasEnabled := enabledState == "enabled" || enabledState == "enabled-runtime"
	// 有节点却 inactive 视为手动停用；failed 视为待恢复，照常重启。
	manuallyStopped := len(previous.Nodes) > 0 && activeState == "inactive"

	var restoreOnce sync.Once
	var restoreErr error
	restore := func(cause error) error {
		restoreOnce.Do(func() {
			restoreErr = m.restoreApply(snapshot, previous, wasActive, wasEnabled, cause)
		})
		return restoreErr
	}
	unregister := registerInterrupt(func() error { return restore(errInterrupted) })
	defer unregister()

	pendingData, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(m.dir, pendingName), pendingData, 0600); err != nil {
		return restore(err)
	}
	steps := []func() error{
		func() error { return atomicWrite(filepath.Join(m.dir, "config.json"), config, 0600) },
		func() error { return m.writeState(next) },
		func() error { return m.writeLinks(next) },
	}
	for _, step := range steps {
		if err = checkInterrupted(); err != nil {
			return restore(err)
		}
		if err = step(); err != nil {
			return restore(err)
		}
	}
	if err = checkInterrupted(); err != nil {
		return restore(err)
	}
	if len(next.Nodes) == 0 {
		if output, err := m.run("systemctl", "stop", unitName); err != nil {
			return restore(withTail("停止节点服务失败", output))
		}
		if output, err := m.run("systemctl", "disable", unitName); err != nil {
			return restore(withTail("取消空服务开机启动失败", output))
		}
	} else if manuallyStopped {
		fmt.Println("提示：服务原本处于停用状态，已保持停用；需要启动请用菜单 8 启动/停止服务。")
		if !wasEnabled {
			fmt.Println("提示：开机自启原本未启用，已保持未启用。")
		}
	} else {
		if output, err := m.run("systemctl", "restart", unitName); err != nil {
			return restore(withTail("节点服务启动失败。"+logHint, output))
		}
		if err = m.waitStable(next.Nodes); err != nil {
			return restore(err)
		}
		// 此前无节点（首次创建）才自动启用自启；原本有节点且
		// 手动取消自启时尊重原状。
		if len(previous.Nodes) == 0 && !wasEnabled {
			if output, err := m.run("systemctl", "enable", unitName); err != nil {
				return restore(withTail("设置开机启动失败", output))
			}
		} else if len(previous.Nodes) > 0 && !wasEnabled {
			fmt.Println("提示：开机自启原本未启用，已保持未启用；需要时用菜单 8 启动服务（会同时启用自启）。")
		}
	}
	if err = checkInterrupted(); err != nil {
		return restore(err)
	}
	if err = os.Remove(filepath.Join(m.dir, pendingName)); err != nil && !os.IsNotExist(err) {
		return restore(friendlyError(err))
	}
	return syncDir(m.dir)
}

// restoreApply 回滚 apply：恢复文件字节与服务 active/enabled
// 原状，并验证服务确实回到原状态。
func (m *Manager) restoreApply(snapshot []fileSnapshot, previous State, wasActive, wasEnabled bool, cause error) error {
	var failures []error
	failures = append(failures, restoreFiles(snapshot))
	if err := os.Remove(filepath.Join(m.dir, pendingName)); err != nil && !os.IsNotExist(err) {
		failures = append(failures, friendlyError(err))
	}
	if wasActive {
		if output, err := m.run("systemctl", "restart", unitName); err != nil {
			failures = append(failures, withTail("回滚后重启服务失败", output))
		} else if len(previous.Nodes) > 0 {
			failures = append(failures, m.waitStable(previous.Nodes))
		} else if output, err := m.run("systemctl", "is-active", "--quiet", unitName); err != nil {
			failures = append(failures, withTail("回滚后服务未恢复运行", output))
		}
	} else {
		if _, err := m.run("systemctl", "stop", unitName); err != nil {
			failures = append(failures, err)
		}
	}
	autostart := "disable"
	if wasEnabled {
		autostart = "enable"
	}
	if _, err := m.run("systemctl", autostart, unitName); err != nil {
		failures = append(failures, err)
	}
	if errors.Join(failures...) != nil {
		return fmt.Errorf("%w；自动恢复未全部成功，请检查服务状态（菜单 5）与日志（菜单 6）", cause)
	}
	return fmt.Errorf("%w；已恢复此前节点配置", cause)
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
	paths := installedPaths()
	marker := filepath.Join(appDir, ".managed")
	_, markerErr := os.Lstat(marker)
	if markerErr == nil {
		// 升级：包内内核可缺席；包内有不合格内核时也不硬拒，
		// 由升级逻辑判断保留现有还是指引重新下载。
		if err = verifyPackageForUpgrade(packageDir, arch); err != nil {
			return err
		}
		return upgradeInstallation(paths, packageDir, arch, realManager())
	} else if !os.IsNotExist(markerErr) {
		return friendlyError(markerErr)
	}
	if upgradeOnly {
		if residuals := residualPaths([]string{paths.App, paths.Data, paths.Unit, paths.Launcher}); len(residuals) > 0 {
			return fmt.Errorf("未发现完整的可升级安装（缺少版本标记），检测到残留：%s；如为上次未完成安装，请运行 nodes uninstall 尽力清理后重新运行 bash install.sh 全新安装", strings.Join(residuals, "、"))
		}
		return errors.New("未发现可升级安装；全新部署请运行 bash install.sh")
	}
	// 全新安装必须已有 install.sh 下载校验过的内核。
	if err = verifyPackage(packageDir, arch, true); err != nil {
		return err
	}
	// 半残安装（上次安装中途崩溃）：已知残留且无节点数据时自动
	// 清理后继续；有节点数据或未知文件时不自动删，给清理指引。
	cleaned, err := cleanupHalfInstall(paths, command)
	if err != nil {
		return err
	}
	if cleaned {
		fmt.Println("已清理上次未完成安装的残留，继续全新安装。")
	}
	return installFresh(paths, packageDir, arch, realManager())
}

func residualPaths(paths []string) []string {
	var residuals []string
	for _, file := range paths {
		if _, err := os.Lstat(file); err == nil {
			residuals = append(residuals, file)
		}
	}
	return residuals
}

func freshInstallPaths(paths []string) error {
	for _, file := range paths {
		if _, err := os.Lstat(file); err != nil && !os.IsNotExist(err) {
			return friendlyError(err)
		}
	}
	if residuals := residualPaths(paths); len(residuals) > 0 {
		return fmt.Errorf("检测到无法识别的已有文件，已保留，未覆盖：%s；如为上次未完成安装的残留，请运行 nodes uninstall 尽力清理后重试，或手动确认后删除", strings.Join(residuals, "、"))
	}
	return nil
}
