package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// BBR 查询与开启：链式/中转链路抖动下默认 cubic 易降速，
// BBR 按带宽发包更稳。菜单 10 查询、11 开启。

const (
	bbrCongestionPath = "/proc/sys/net/ipv4/tcp_congestion_control"
	bbrAvailablePath  = "/proc/sys/net/ipv4/tcp_available_congestion_control"
	bbrQdiscPath      = "/proc/sys/net/core/default_qdisc"
	sysctlConfPath    = "/etc/sysctl.conf"
)

type bbrEnv struct {
	congestionPath string
	availablePath  string
	qdiscPath      string
	confPath       string
	run            commandRunner
}

func realBBREnv() bbrEnv {
	return bbrEnv{
		congestionPath: bbrCongestionPath,
		availablePath:  bbrAvailablePath,
		qdiscPath:      bbrQdiscPath,
		confPath:       sysctlConfPath,
		run:            command,
	}
}

func readSysctlValue(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// bbrStatus 返回当前拥塞控制算法与默认队列，enabled 表示 BBR 已开启
// （算法为 bbr 且队列为 fq）。
func (e bbrEnv) bbrStatus() (congestion, qdisc string, enabled bool, err error) {
	congestion, err = readSysctlValue(e.congestionPath)
	if err != nil {
		return "", "", false, fmt.Errorf("读取当前拥塞控制算法失败：%w", err)
	}
	qdisc, err = readSysctlValue(e.qdiscPath)
	if err != nil {
		return "", "", false, fmt.Errorf("读取当前默认队列失败：%w", err)
	}
	return congestion, qdisc, congestion == "bbr" && qdisc == "fq", nil
}

func printBBRStatus() error {
	congestion, qdisc, enabled, err := realBBREnv().bbrStatus()
	if err != nil {
		return err
	}
	fmt.Printf("当前 TCP 拥塞控制算法：%s\n当前默认队列（qdisc）：%s\n", congestion, qdisc)
	if enabled {
		fmt.Println("BBR 已开启（bbr + fq）。")
	} else {
		fmt.Println("BBR 未开启。可用菜单 11 开启 BBR。")
	}
	return nil
}

// enableBBR 把两行写入 sysctl.conf（已有同名键先移除，避免重复或
// 旧值冲突），sysctl -p 生效后回读验证；内核不支持 bbr 时如实报错。
func (e bbrEnv) enableBBR() error {
	// 先尝试加载 tcp_bbr 模块；失败不立即报错，下面按可用列表判断。
	_, _ = e.run("modprobe", "tcp_bbr")
	available, err := readSysctlValue(e.availablePath)
	if err != nil {
		return fmt.Errorf("读取内核可用拥塞控制算法失败：%w", err)
	}
	supported := false
	for _, name := range strings.Fields(available) {
		if name == "bbr" {
			supported = true
		}
	}
	if !supported {
		return fmt.Errorf("本机内核不支持 BBR（可用算法：%s），未做任何修改", available)
	}

	existing, err := os.ReadFile(e.confPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取 %s 失败：%w", e.confPath, err)
	}
	var kept []string
	for _, line := range strings.Split(string(existing), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "net.core.default_qdisc") ||
			strings.HasPrefix(trimmed, "net.ipv4.tcp_congestion_control") {
			continue
		}
		kept = append(kept, line)
	}
	content := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if content != "" {
		content += "\n"
	}
	content += "net.core.default_qdisc=fq\nnet.ipv4.tcp_congestion_control=bbr\n"
	if err := os.WriteFile(e.confPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败：%w", e.confPath, err)
	}

	if output, err := e.run("sysctl", "-p"); err != nil {
		return withTail("sysctl -p 执行失败，BBR 未生效", output)
	}
	congestion, qdisc, enabled, err := e.bbrStatus()
	if err != nil {
		return err
	}
	if !enabled {
		return fmt.Errorf("已写入 %s 并执行 sysctl -p，但当前算法为 %s、队列为 %s，BBR 未生效（内核可能不支持 fq/bbr）", e.confPath, congestion, qdisc)
	}
	return nil
}

func enableBBRAndReport() error {
	if err := realBBREnv().enableBBR(); err != nil {
		return err
	}
	fmt.Println("BBR 已开启：net.core.default_qdisc=fq，net.ipv4.tcp_congestion_control=bbr，已写入 /etc/sysctl.conf 并生效，重启后保持。")
	return nil
}
