package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func serviceFlags(run commandRunner) (bool, bool, error) {
	raw, err := run("systemctl", "is-active", unitName)
	active := strings.TrimSpace(string(raw))
	if (active != "active" && active != "inactive" && active != "failed") || (active == "active" && err != nil) {
		return false, false, errors.New("服务正在切换或无法读取状态，未修改配置")
	}
	raw, err = run("systemctl", "is-enabled", unitName)
	enabled := strings.TrimSpace(string(raw))
	if (enabled != "enabled" && enabled != "disabled") || (enabled == "enabled" && err != nil) {
		return false, false, errors.New("无法读取服务自启状态，未修改配置")
	}
	return active == "active", enabled == "enabled", nil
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

// A local process check, not a promise that a remote client can connect.
func (m *Manager) serviceStatus() (string, string, bool) {
	s, err := m.load()
	if err != nil {
		return "ERROR", "31", false
	}
	raw, err := m.run("systemctl", "show", unitName, "--property=LoadState", "--property=ActiveState", "--property=SubState", "--property=MainPID", "--property=Result")
	if err != nil {
		return "ERROR", "31", false
	}
	p := properties(raw)
	if p["LoadState"] != "loaded" {
		return "ERROR", "31", false
	}
	if p["ActiveState"] == "failed" || (p["Result"] != "" && p["Result"] != "success") {
		return "ERROR", "31", false
	}
	if p["ActiveState"] == "activating" || p["ActiveState"] == "deactivating" || p["ActiveState"] == "reloading" {
		return "WAIT", "33", true
	}
	if len(s.Nodes) == 0 && p["ActiveState"] == "inactive" {
		return "NO NODES", "33", true
	}
	if p["ActiveState"] == "inactive" {
		return "STOPPED", "31", false
	}
	pid, _ := strconv.Atoi(p["MainPID"])
	if p["ActiveState"] != "active" || p["SubState"] != "running" || pid <= 0 || len(s.Nodes) == 0 {
		return "ERROR", "31", false
	}
	return "RUNNING", "32", true
}

func (m *Manager) printStatus() bool {
	label, color, ok := m.serviceStatus()
	fmt.Printf("\x1b[%sm%s\x1b[0m\n", color, label)
	return ok
}
