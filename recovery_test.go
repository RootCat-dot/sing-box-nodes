package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func appliedManager(t *testing.T) (*Manager, *serviceFixture, State) {
	t.Helper()
	m := &Manager{dir: t.TempDir(), core: "core-fixture", listen: "127.0.0.1"}
	service := newServiceFixture(t)
	m.run = service.run
	state := State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}}
	if err := m.apply(state); err != nil {
		t.Fatal(err)
	}
	return m, service, state
}

func TestStateBackupRecovery(t *testing.T) {
	m, _, state := appliedManager(t)
	backup, err := os.ReadFile(filepath.Join(m.dir, stateBackupName))
	if err != nil {
		t.Fatal("backup not retained after apply", err)
	}
	current, _ := os.ReadFile(filepath.Join(m.dir, "state.json"))
	if string(backup) != string(current) {
		t.Fatal("backup differs from state")
	}
	// state 损坏自动从备份恢复并继续工作。
	if err = os.WriteFile(filepath.Join(m.dir, "state.json"), []byte("corrupt{"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := m.load()
	if err != nil || len(loaded.Nodes) != 1 || loaded.Nodes[0].ID != state.Nodes[0].ID {
		t.Fatal("corrupt state not recovered from backup", err)
	}
	if _, err = parseState(mustRead(t, filepath.Join(m.dir, "state.json"))); err != nil {
		t.Fatal("state.json not restored", err)
	}
	// state 缺失同样恢复。
	if err = os.Remove(filepath.Join(m.dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if loaded, err = m.load(); err != nil || len(loaded.Nodes) != 1 {
		t.Fatal("missing state not recovered from backup", err)
	}
	// 备份也损坏时明确报错且保留原文件。
	os.WriteFile(filepath.Join(m.dir, "state.json"), []byte("corrupt{"), 0600)
	os.WriteFile(filepath.Join(m.dir, stateBackupName), []byte("also corrupt"), 0600)
	if _, err = m.load(); err == nil || !strings.Contains(err.Error(), stateBackupName) {
		t.Fatal("unrecoverable state not reported with backup guidance", err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writePending(t *testing.T, m *Manager, s State) {
	t.Helper()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(m.dir, pendingName), data)
}

func TestPendingCommittedReconcilesOnLoad(t *testing.T) {
	m, service, old := appliedManager(t)
	next := State{Schema: 1, Nodes: append(append([]Node{}, old.Nodes...), sample(t, "vless", defaultSNI, 24443))}
	// 模拟崩溃在 state 已写、服务未重启时：state=next，config 还是旧的。
	if err := m.writeState(next); err != nil {
		t.Fatal(err)
	}
	writePending(t, m, next)
	service.commands = nil
	loaded, err := m.load()
	if err != nil || len(loaded.Nodes) != 2 {
		t.Fatal("committed pending not reconciled", err)
	}
	rendered, _ := render(next, m.listen)
	if string(mustRead(t, filepath.Join(m.dir, "config.json"))) != string(rendered) {
		t.Fatal("config not converged to committed state")
	}
	if _, err = os.Lstat(filepath.Join(m.dir, pendingName)); !os.IsNotExist(err) {
		t.Fatal("pending not cleaned after reconcile")
	}
	if !strings.Contains(strings.Join(service.commands, "\n"), "restart") {
		t.Fatal("running service not restarted to load committed config", service.commands)
	}
}

func TestPendingUncommittedRollsBackConfigOnLoad(t *testing.T) {
	m, service, old := appliedManager(t)
	next := State{Schema: 1, Nodes: append(append([]Node{}, old.Nodes...), sample(t, "vless", defaultSNI, 24443))}
	// 模拟崩溃在 config 已写、state 未写时：config=next，state=old。
	renderedNext, _ := render(next, m.listen)
	writeTestFile(t, filepath.Join(m.dir, "config.json"), renderedNext)
	writePending(t, m, next)
	service.commands = nil
	loaded, err := m.load()
	if err != nil || len(loaded.Nodes) != 1 {
		t.Fatal("uncommitted pending not rolled back", err)
	}
	renderedOld, _ := render(old, m.listen)
	if string(mustRead(t, filepath.Join(m.dir, "config.json"))) != string(renderedOld) {
		t.Fatal("config not restored to previous state")
	}
	if _, err = os.Lstat(filepath.Join(m.dir, pendingName)); !os.IsNotExist(err) {
		t.Fatal("pending not cleaned after rollback")
	}
	if strings.Contains(strings.Join(service.commands, "\n"), "restart") {
		t.Fatal("uncommitted transaction restarted service", service.commands)
	}
}

func TestApplyCleansOwnTempFiles(t *testing.T) {
	m, _, state := appliedManager(t)
	for _, name := range []string{".validate-abc.json", ".nodes-xyz", "foreign.txt"} {
		writeTestFile(t, filepath.Join(m.dir, name), []byte("x"))
	}
	if err := m.apply(state); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".validate-abc.json", ".nodes-xyz"} {
		if _, err := os.Lstat(filepath.Join(m.dir, name)); !os.IsNotExist(err) {
			t.Fatal("own temp residue not cleaned", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(m.dir, "foreign.txt")); err != nil {
		t.Fatal("foreign file removed by temp cleanup")
	}
}

func TestApplyRespectsManuallyStoppedService(t *testing.T) {
	m, service, state := appliedManager(t)
	service.active = false
	service.enabled = false
	service.commands = nil
	next := State{Schema: 1, Nodes: append(append([]Node{}, state.Nodes...), sample(t, "vless", defaultSNI, 24443))}
	if err := m.apply(next); err != nil {
		t.Fatal(err)
	}
	if service.active || service.enabled {
		t.Fatal("apply revived manually stopped/disabled service")
	}
	for _, cmd := range service.commands {
		action := strings.Fields(cmd)[1]
		if action == "restart" || action == "enable" || action == "start" {
			t.Fatal("apply touched stopped service", cmd)
		}
	}
	// 菜单显式启动/停止才改变状态。
	if err := m.startService(next); err != nil {
		t.Fatal(err)
	}
	if !service.active || !service.enabled {
		t.Fatal("explicit start did not start+enable")
	}
	if err := m.stopService(); err != nil {
		t.Fatal(err)
	}
	if service.active || service.enabled {
		t.Fatal("explicit stop did not stop+disable")
	}
}

func TestApplyRespectsDisabledAutostartWhileRunning(t *testing.T) {
	m, service, state := appliedManager(t)
	service.enabled = false
	service.commands = nil
	next := State{Schema: 1, Nodes: append(append([]Node{}, state.Nodes...), sample(t, "vless", defaultSNI, 24443))}
	if err := m.apply(next); err != nil {
		t.Fatal(err)
	}
	if !service.active || service.enabled {
		t.Fatal("running-but-disabled state not respected", service.active, service.enabled)
	}
}

func TestWaitStableRequiresListeningPorts(t *testing.T) {
	m, service, state := appliedManager(t)
	m.probe = func([]Node) error { return errors.New("节点端口 25000 尚无监听") }
	if err := m.waitStable(state.Nodes); err == nil || !strings.Contains(err.Error(), "尚无监听") {
		t.Fatal("unstable service reported stable", err)
	}
	m.probe = func([]Node) error { return nil }
	if err := m.waitStable(state.Nodes); err != nil {
		t.Fatal("stable service rejected", err)
	}
	// apply 时端口始终无监听应回滚到此前状态。
	m.probe = func([]Node) error { return errors.New("节点端口尚无监听") }
	next := State{Schema: 1, Nodes: append(append([]Node{}, state.Nodes...), sample(t, "vless", defaultSNI, 24443))}
	if err := m.apply(next); err == nil {
		t.Fatal("apply succeeded without listening ports")
	}
	loaded, err := m.load()
	if err != nil || len(loaded.Nodes) != 1 {
		t.Fatal("state not rolled back after unstable start", err)
	}
	_ = service
}

func TestApplyRechecksNewPortOccupancy(t *testing.T) {
	m, service, state := appliedManager(t)
	m.portAvailable = func(int, bool) bool { return false }
	service.commands = nil
	next := State{Schema: 1, Nodes: append(append([]Node{}, state.Nodes...), sample(t, "vless", defaultSNI, 24443))}
	err := m.apply(next)
	if err == nil || !strings.Contains(err.Error(), "24443") || !strings.Contains(err.Error(), "已被占用") {
		t.Fatal("occupied new port not rejected at apply", err)
	}
	loaded, _ := m.load()
	if len(loaded.Nodes) != 1 {
		t.Fatal("state changed despite occupied port")
	}
	if strings.Contains(strings.Join(service.commands, "\n"), "restart") {
		t.Fatal("service restarted despite occupied port")
	}
}

func TestServiceStateGuidance(t *testing.T) {
	cases := []struct{ active, enabled, want string }{
		{"active", "masked", "unmask"},
		{"active", "static", "static"},
		{"activating", "enabled", "稍候"},
		{"active", "indirect", "install.sh"},
	}
	for _, tc := range cases {
		run := func(name string, args ...string) ([]byte, error) {
			if args[0] == "is-active" {
				if tc.active == "active" {
					return []byte("active\n"), nil
				}
				return []byte(tc.active + "\n"), errors.New(tc.active)
			}
			return []byte(tc.enabled + "\n"), errors.New(tc.enabled)
		}
		if _, _, err := serviceState(run); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatal(tc, "guidance missing", err)
		}
	}
}

func TestLogsAndCheckFailureTail(t *testing.T) {
	m := &Manager{dir: t.TempDir(), core: "core-fixture", listen: "127.0.0.1"}
	var gotArgs []string
	m.run = func(name string, args ...string) ([]byte, error) {
		gotArgs = append([]string{name}, args...)
		return []byte("line1\nline2\n"), nil
	}
	logs, err := m.logs()
	if err != nil || !strings.Contains(logs, "line2") {
		t.Fatal("logs failed", err)
	}
	want := "journalctl -u sing-box-nodes -n 50 --no-pager"
	if strings.Join(gotArgs, " ") != want {
		t.Fatal("unexpected journalctl invocation", gotArgs)
	}
	m.run = func(name string, args ...string) ([]byte, error) {
		return []byte("FATAL decode config: bad field"), errors.New("check failed")
	}
	err = m.apply(State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}})
	if err == nil || !strings.Contains(err.Error(), "FATAL decode config") {
		t.Fatal("check failure without output tail", err)
	}
}

func TestStatusReportChineseMultiline(t *testing.T) {
	m := &Manager{dir: t.TempDir()}
	state := State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}}
	if err := m.writeState(state); err != nil {
		t.Fatal(err)
	}
	m.run = func(name string, args ...string) ([]byte, error) {
		return []byte("LoadState=loaded\nActiveState=active\nSubState=running\nMainPID=4321\nResult=success\nUnitFileState=enabled\n"), nil
	}
	report := m.statusReport()
	for _, want := range []string{"运行状态：运行中", "开机自启：已启用", "节点数量：1", "25000", "进程 PID：4321"} {
		if !strings.Contains(report.text, want) {
			t.Fatal("status missing", want, report.text)
		}
	}
	if !report.ok {
		t.Fatal("healthy status not ok")
	}
	m.run = func(name string, args ...string) ([]byte, error) {
		return []byte("LoadState=masked\nActiveState=inactive\nSubState=dead\nMainPID=0\nResult=success\nUnitFileState=masked\n"), nil
	}
	report = m.statusReport()
	if report.ok || !strings.Contains(report.text, "masked") || !strings.Contains(report.text, "unmask") {
		t.Fatal("masked status without guidance", report.text)
	}
}

func TestApplyFixesPermissionDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 Unix 权限位，跳过权限漂移断言")
	}
	m, _, state := appliedManager(t)
	os.Chmod(m.dir, 0755)
	for _, name := range []string{"config.json", "state.json", "links.txt", stateBackupName} {
		os.Chmod(filepath.Join(m.dir, name), 0644)
	}
	if err := m.apply(state); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Lstat(m.dir)
	if info.Mode().Perm() != 0700 {
		t.Fatal("data dir permission not fixed", info.Mode().Perm())
	}
	for _, name := range []string{"config.json", "state.json", "links.txt", stateBackupName} {
		info, _ = os.Lstat(filepath.Join(m.dir, name))
		if info.Mode().Perm() != 0600 {
			t.Fatal("file permission not fixed", name, info.Mode().Perm())
		}
	}
}

func TestDowngradeErrorNamesVersions(t *testing.T) {
	err := installationVersionError("9.9.9")
	if err == nil || !strings.Contains(err.Error(), "9.9.9") || !strings.Contains(err.Error(), version) || !strings.Contains(err.Error(), "降级") {
		t.Fatal("downgrade error unclear", err)
	}
	err = installationVersionError("1.0.4")
	if err == nil || !strings.Contains(err.Error(), "1.0.4") || !strings.Contains(err.Error(), version) {
		t.Fatal("too-old error unclear", err)
	}
}

func TestInterruptGuardRollsBackAndExits(t *testing.T) {
	previousGrace, previousExit := interruptGrace, exitProcess
	interruptGrace = 30 * time.Millisecond
	exitCode := 0
	exitProcess = func(code int) { exitCode = code }
	t.Cleanup(func() { interruptGrace, exitProcess = previousGrace, previousExit })

	cleaned := false
	unregister := registerInterrupt(func() error { cleaned = true; return nil })
	interruptReceived(os.Interrupt)
	if !cleaned || exitCode != 130 {
		t.Fatal("interrupt did not roll back and exit 130", cleaned, exitCode)
	}
	unregister()

	// 事务在检查点自行回滚：标记后 checkInterrupted 可见，
	// unregister 后信号处理退出且不再重复清理。
	cleaned = false
	exitCode = 0
	interruptGrace = 5 * time.Second
	unregister = registerInterrupt(func() error { cleaned = true; return nil })
	done := make(chan struct{})
	go func() { interruptReceived(os.Interrupt); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for checkInterrupted() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if checkInterrupted() == nil {
		t.Fatal("interrupt flag not visible at checkpoint")
	}
	unregister()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("interrupt handler did not exit after unregister")
	}
	if cleaned || exitCode != 130 {
		t.Fatal("checkpoint rollback path mishandled", cleaned, exitCode)
	}
}

func TestCleanupHalfInstall(t *testing.T) {
	root := t.TempDir()
	p := uninstallPaths{App: filepath.Join(root, "app"), Data: filepath.Join(root, "data"), Unit: filepath.Join(root, "unit"), Launcher: filepath.Join(root, "sb")}
	setup := func(withNodes bool) {
		if err := os.MkdirAll(p.Data, 0700); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(p.App, "nodes"), []byte("manager"))
		writeTestFile(t, filepath.Join(p.App, "sing-box"), []byte("core"))
		m := &Manager{dir: p.Data}
		state := State{Schema: 1, Nodes: []Node{}}
		if withNodes {
			state.Nodes = append(state.Nodes, sample(t, "ss2022", "", 25000))
		}
		if err := m.writeState(state); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(p.Data, "config.json"), []byte("{}"))
		writeTestFile(t, filepath.Join(p.Data, "links.txt"), []byte(""))
		writeTestFile(t, p.Unit, []byte(serviceUnit))
		writeTestFile(t, p.Launcher, []byte(launcherBody))
	}
	run := func(name string, args ...string) ([]byte, error) { return nil, nil }
	// 有节点数据：不自动清理。
	setup(true)
	cleaned, err := cleanupHalfInstall(p, run)
	if err != nil || cleaned {
		t.Fatal("half install with nodes auto-cleaned", cleaned, err)
	}
	if _, err = os.Lstat(filepath.Join(p.Data, "state.json")); err != nil {
		t.Fatal("node state deleted")
	}
	// 无节点已知残留：自动清理。
	os.RemoveAll(p.App)
	os.RemoveAll(p.Data)
	os.Remove(p.Unit)
	os.Remove(p.Launcher)
	setup(false)
	cleaned, err = cleanupHalfInstall(p, run)
	if err != nil || !cleaned {
		t.Fatal("known half-install residue not cleaned", cleaned, err)
	}
	for _, path := range []string{p.App, p.Data, p.Unit, p.Launcher} {
		if _, err = os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("residue remains", path)
		}
	}
	// 未知文件：不自动清理。
	setup(false)
	writeTestFile(t, filepath.Join(p.App, "foreign"), []byte("x"))
	cleaned, err = cleanupHalfInstall(p, run)
	if err != nil || cleaned {
		t.Fatal("foreign residue auto-cleaned", cleaned, err)
	}
}

func TestFixedDirectoryNamesExtraAndMissing(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "known"), []byte("x"))
	writeTestFile(t, filepath.Join(dir, "mystery"), []byte("x"))
	err := fixedDirectoryOptional(dir, []string{"known", "absent"}, nil)
	if err == nil || !strings.Contains(err.Error(), "mystery") {
		t.Fatal("extra file not named", err)
	}
	os.Remove(filepath.Join(dir, "mystery"))
	err = fixedDirectoryOptional(dir, []string{"known", "absent"}, []string{"optional"})
	if err == nil || !strings.Contains(err.Error(), "absent") {
		t.Fatal("missing file not named", err)
	}
}
