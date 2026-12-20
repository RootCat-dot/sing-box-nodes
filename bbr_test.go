package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeBBREnv(t *testing.T, congestion, qdisc, available, conf string) bbrEnv {
	t.Helper()
	dir := t.TempDir()
	write := func(name, value string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	env := bbrEnv{
		congestionPath: write("congestion", congestion+"\n"),
		availablePath:  write("available", available+"\n"),
		qdiscPath:      write("qdisc", qdisc+"\n"),
		confPath:       write("sysctl.conf", conf),
	}
	env.run = func(name string, args ...string) ([]byte, error) {
		if name == "sysctl" {
			// 模拟 sysctl -p 生效：回读值变为 bbr/fq。
			_ = os.WriteFile(env.congestionPath, []byte("bbr\n"), 0o644)
			_ = os.WriteFile(env.qdiscPath, []byte("fq\n"), 0o644)
		}
		return nil, nil
	}
	return env
}

func TestBBRStatus(t *testing.T) {
	env := fakeBBREnv(t, "cubic", "fq_codel", "reno cubic bbr", "")
	congestion, qdisc, enabled, err := env.bbrStatus()
	if err != nil || congestion != "cubic" || qdisc != "fq_codel" || enabled {
		t.Fatalf("未开启状态判断错误: %s %s %v %v", congestion, qdisc, enabled, err)
	}
	env = fakeBBREnv(t, "bbr", "fq", "reno cubic bbr", "")
	if _, _, enabled, err = env.bbrStatus(); err != nil || !enabled {
		t.Fatalf("已开启状态判断错误: %v %v", enabled, err)
	}
}

func TestEnableBBRWritesOnceAndVerifies(t *testing.T) {
	conf := "# 注释\nnet.ipv4.tcp_congestion_control=cubic\nvm.swappiness=10\n"
	env := fakeBBREnv(t, "cubic", "fq_codel", "reno cubic bbr", conf)
	if err := env.enableBBR(); err != nil {
		t.Fatal(err)
	}
	// 重复开启不重复添加。
	if err := env.enableBBR(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(env.confPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Count(text, "net.core.default_qdisc=fq") != 1 ||
		strings.Count(text, "net.ipv4.tcp_congestion_control=bbr") != 1 ||
		strings.Contains(text, "cubic") ||
		!strings.Contains(text, "vm.swappiness=10") {
		t.Fatalf("sysctl.conf 内容错误:\n%s", text)
	}
}

func TestEnableBBRUnsupportedKernel(t *testing.T) {
	env := fakeBBREnv(t, "cubic", "fq_codel", "reno cubic", "")
	err := env.enableBBR()
	if err == nil || !strings.Contains(err.Error(), "不支持 BBR") {
		t.Fatalf("内核不支持时应如实报错: %v", err)
	}
	data, _ := os.ReadFile(env.confPath)
	if len(data) != 0 {
		t.Fatalf("不支持时不应修改 sysctl.conf: %q", data)
	}
}
