// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// serviceState 读取服务 active/enabled 原始状态，并把 masked、
// activating、static 等特殊状态译成中文说明与解除指引，而不是
// 笼统拒绝。返回的两个字符串是 systemctl 原始输出。
func serviceState(run commandRunner) (string, string, error) {
	raw, err := run("systemctl", "is-active", unitName)
	active := strings.TrimSpace(string(raw))
	switch active {
	case "active":
		if err != nil {
			return "", "", errors.New("无法读取服务运行状态，未修改配置")
		}
	case "inactive", "failed":
		// is-active 对非 active 返回非 0，属正常。
	case "activating", "deactivating", "reloading":
		return "", "", fmt.Errorf("服务正在切换状态（%s），请稍候片刻再操作；若长时间如此，%s", active, logHint)
	default:
		if active == "" {
			active = "未知"
		}
		return "", "", fmt.Errorf("无法识别服务运行状态（%s），未修改配置；%s", active, logHint)
	}
	raw, err = run("systemctl", "is-enabled", unitName)
	enabled := strings.TrimSpace(string(raw))
	switch enabled {
	case "enabled", "enabled-runtime":
		if err != nil {
			return "", "", errors.New("无法读取服务自启状态，未修改配置")
		}
	case "disabled":
	case "masked":
		return "", "", fmt.Errorf("服务已被屏蔽（masked），无法启动与自启，未修改配置；解除屏蔽请运行 systemctl unmask %s 后重试", unitName)
	case "static":
		return "", "", errors.New("服务为 static 状态（unit 缺少 [Install] 配置或已被改动），本工具无法设置自启，未修改配置；请重新运行 bash install.sh 升级修复 unit 后重试")
	case "indirect", "linked", "linked-runtime", "generated", "transient", "alias", "bad":
		return "", "", fmt.Errorf("服务自启状态异常（%s），未修改配置；请重新运行 bash install.sh 升级修复 unit 后重试", enabled)
	default:
		if enabled == "" {
			enabled = "未知"
		}
		return "", "", fmt.Errorf("无法识别服务自启状态（%s），未修改配置", enabled)
	}
	return active, enabled, nil
}

func serviceFlags(run commandRunner) (bool, bool, error) {
	active, enabled, err := serviceState(run)
	if err != nil {
		return false, false, err
	}
	return active == "active", enabled == "enabled" || enabled == "enabled-runtime", nil
}

func validArguments(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if len(args) == 2 {
		return (args[0] == "install" || args[0] == "upgrade") && args[1] != ""
	}
	if len(args) != 1 {
		return false
	}
	switch args[0] {
	case "links", "status", "version", "uninstall":
		return true
	}
	return false
}

func properties(raw []byte) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	return values
}

type statusReport struct {
	label, color string
	ok           bool
	text         string
}

// statusReport 生成中文多行状态：运行状态/开机自启/节点数与
// 端口/PID。本地进程检查，不承诺远程客户端一定能连通。
func (m *Manager) statusReport() statusReport {
	s, err := m.load()
	if err != nil {
		return statusReport{"ERROR", "31", false,
			"运行状态：无法读取节点状态\n原因：" + err.Error() + "\n"}
	}
	raw, err := m.run("systemctl", "show", unitName,
		"--property=LoadState", "--property=ActiveState", "--property=SubState",
		"--property=MainPID", "--property=Result", "--property=UnitFileState")
	if err != nil {
		return statusReport{"ERROR", "31", false,
			"运行状态：无法查询 systemd 服务\n" + logHint + "\n"}
	}
	p := properties(raw)
	pid, _ := strconv.Atoi(p["MainPID"])
	ports := make([]string, 0, len(s.Nodes))
	for _, node := range s.Nodes {
		ports = append(ports, strconv.Itoa(node.Port))
	}
	var label, color, running string
	ok := false
	switch {
	case p["LoadState"] == "masked":
		label, color, running = "ERROR", "31", "服务已被屏蔽（masked），解除请运行 systemctl unmask "+unitName
	case p["LoadState"] != "loaded":
		label, color, running = "ERROR", "31", "服务未被 systemd 加载（"+p["LoadState"]+"），请重新运行 bash install.sh 修复"
	case p["ActiveState"] == "failed" || (p["Result"] != "" && p["Result"] != "success" && p["ActiveState"] != "activating"):
		label, color, running = "ERROR", "31", "运行异常（failed）"
	case p["ActiveState"] == "activating" || p["ActiveState"] == "deactivating" || p["ActiveState"] == "reloading":
		if p["Result"] != "" && p["Result"] != "success" {
			label, color, running = "ERROR", "31", "反复启动失败（"+p["SubState"]+"）"
		} else {
			label, color, running = "WAIT", "33", "正在切换状态（"+p["ActiveState"]+"），请稍候"
		}
	case len(s.Nodes) == 0 && p["ActiveState"] == "inactive":
		label, color, running, ok = "NO NODES", "33", "暂无节点，服务未运行", true
	case p["ActiveState"] == "inactive":
		label, color, running = "STOPPED", "31", "已停止（手动停用或未启动，可用菜单 8 启动）"
	case p["ActiveState"] != "active" || p["SubState"] != "running" || pid <= 0 || len(s.Nodes) == 0:
		label, color, running = "ERROR", "31", "状态异常（"+p["ActiveState"]+"/"+p["SubState"]+"）"
	default:
		label, color, running, ok = "RUNNING", "32", "运行中", true
	}
	autostart := map[string]string{
		"enabled":         "已启用",
		"enabled-runtime": "已启用（仅本次开机）",
		"disabled":        "未启用",
		"masked":          "已被屏蔽（masked）",
		"static":          "static（无法自启，unit 可能被改动，请重跑 bash install.sh 修复）",
	}[p["UnitFileState"]]
	if autostart == "" {
		if p["UnitFileState"] == "" {
			autostart = "未知"
		} else {
			autostart = p["UnitFileState"]
		}
	}
	pidText := "无"
	if pid > 0 {
		pidText = strconv.Itoa(pid)
	}
	portsText := "无"
	if len(ports) > 0 {
		portsText = strings.Join(ports, ", ")
	}
	text := fmt.Sprintf("运行状态：%s\n开机自启：%s\n节点数量：%d（端口：%s）\n进程 PID：%s\n",
		running, autostart, len(s.Nodes), portsText, pidText)
	if !ok && label == "ERROR" {
		text += logHint + "\n"
	}
	return statusReport{label, color, ok, text}
}

func (m *Manager) serviceStatus() (string, string, bool) {
	report := m.statusReport()
	return report.label, report.color, report.ok
}

func (m *Manager) printStatus() bool {
	report := m.statusReport()
	fmt.Printf("\x1b[%sm%s\x1b[0m\n%s", report.color, report.label, report.text)
	return report.ok
}
