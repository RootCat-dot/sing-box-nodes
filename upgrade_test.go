package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func upgradeFixture(t *testing.T, hasNodes bool) (*uninstallFixture, *Manager, string) {
	t.Helper()
	f := newUninstallFixture(t)
	p := f.u.paths
	pkg := t.TempDir()
	// 内核不再随包提供，升级包里只有管理程序；现有内核摘要按官方
	// 内核二进制校验，测试里把期望摘要换成夹具内核的摘要。
	previousContainer := inContainer
	inContainer = func() bool { return false }
	t.Cleanup(func() { inContainer = previousContainer })
	coreHash := sha256.Sum256([]byte("core"))
	previous := coreBinarySHA256["amd64"]
	coreBinarySHA256["amd64"] = hex.EncodeToString(coreHash[:])
	t.Cleanup(func() { coreBinarySHA256["amd64"] = previous })
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "nodes"), []byte("new-manager"))
	m := &Manager{dir: p.Data, core: filepath.Join(p.App, "sing-box"), listen: "::"}
	state := State{Schema: 1, Nodes: []Node{}}
	if hasNodes {
		state.Nodes = append(state.Nodes, sample(t, "ss2022", "", 24443))
	}
	raw, err := render(state, m.listen)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.Data, "config.json"), raw)
	if err = m.writeState(state); err != nil {
		t.Fatal(err)
	}
	if err = m.writeLinks(state); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.App, ".managed"), []byte("1.0.5\n"))
	metadata, err := os.ReadFile(filepath.Join(p.App, ".ownership.json"))
	if err != nil {
		t.Fatal(err)
	}
	var own ownership
	if err = json.Unmarshal(metadata, &own); err != nil {
		t.Fatal(err)
	}
	own.Version = "1.0.5"
	metadata, err = json.MarshalIndent(own, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.App, ".ownership.json"), metadata)
	m.run = func(name string, args ...string) ([]byte, error) {
		if name == m.core {
			if len(args) != 3 || args[0] != "check" || args[1] != "-c" {
				t.Fatal("unexpected core command", args)
			}
			return nil, nil
		}
		return f.u.run(name, args...)
	}
	return f, m, pkg
}
func preserveFixtureFiles(t *testing.T, paths []string) func() {
	t.Helper()
	before := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = string(data)
	}
	return func() {
		t.Helper()
		for path, want := range before {
			data, err := os.ReadFile(path)
			if err != nil || string(data) != want {
				t.Fatal("file unexpectedly changed", path, err)
			}
		}
	}
}
func TestUpgradePreservesLiveNodesAndDoesNotRestartCore(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	check := preserveFixtureFiles(t, []string{p.Unit, p.Launcher, filepath.Join(p.App, "sing-box"), filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, "config.json"), filepath.Join(p.Data, "links.txt")})
	for i := 0; i < 2; i++ {
		if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
			t.Fatal(err)
		}
		check()
		if err := verifyOwnedInstallation(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range f.commands {
		switch strings.Fields(cmd)[0] {
		case "stop", "restart", "start", "enable", "disable", "reset-failed":
			t.Fatal("healthy service changed", cmd)
		}
	}
	marker, err := os.ReadFile(filepath.Join(p.App, ".managed"))
	if err != nil || strings.TrimSpace(string(marker)) != version {
		t.Fatal("wrong new version", err)
	}
}
func TestUpgradeRecoversDisabledServiceAfterFailedUninstall(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	f.active = false
	f.enabled = false
	f.fail = "reset-failed"
	check := preserveFixtureFiles(t, []string{filepath.Join(f.u.paths.Data, "state.json"), filepath.Join(f.u.paths.Data, "links.txt"), filepath.Join(f.u.paths.Data, "config.json")})
	if err := upgradeInstallation(f.u.paths, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	check()
	if !f.active || !f.enabled {
		t.Fatal("failed-uninstall service not recovered")
	}
}
func TestUpgradeFailureRollsBackManagerAndServiceState(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	f.active = false
	f.enabled = false
	f.fail = "start"
	check := preserveFixtureFiles(t, []string{filepath.Join(p.App, "nodes"), filepath.Join(p.App, ".managed"), filepath.Join(p.App, ".ownership.json"), filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, "config.json"), filepath.Join(p.Data, "links.txt")})
	if err := upgradeInstallation(p, pkg, "amd64", m); err == nil {
		t.Fatal("failed start accepted")
	}
	check()
	if f.active || f.enabled {
		t.Fatal("original inactive/disabled state not restored")
	}
}
func TestUpgradeRejectsInvalidInstallationWithoutChangingIt(t *testing.T) {
	for _, kind := range []string{"foreign launcher", "unknown version", "different core"} {
		t.Run(kind, func(t *testing.T) {
			f, m, pkg := upgradeFixture(t, true)
			p := f.u.paths
			switch kind {
			case "foreign launcher":
				writeTestFile(t, p.Launcher, []byte("other program"))
			case "unknown version":
				writeTestFile(t, filepath.Join(p.App, ".managed"), []byte("unknown"))
			case "different core":
				coreBinarySHA256["amd64"] = strings.Repeat("0", 64)
			}
			check := preserveFixtureFiles(t, []string{filepath.Join(p.App, "nodes"), filepath.Join(p.App, ".managed"), filepath.Join(p.App, ".ownership.json"), filepath.Join(p.Data, "state.json")})
			err := upgradeInstallation(p, pkg, "amd64", m)
			if err == nil {
				t.Fatal("unsafe upgrade accepted")
			}
			if kind == "different core" && !strings.Contains(err.Error(), "install.sh") {
				t.Fatal("core mismatch without recovery guidance", err)
			}
			if kind == "unknown version" && !strings.Contains(err.Error(), "unknown") {
				t.Fatal("version error without installed version", err)
			}
			check()
			f.assertNoMutation(t)
		})
	}
}
func TestUpgradeWithoutNodesDoesNotStartEmptyService(t *testing.T) {
	f, m, pkg := upgradeFixture(t, false)
	f.active = false
	f.enabled = false
	if err := upgradeInstallation(f.u.paths, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	if f.active || f.enabled {
		t.Fatal("empty service started")
	}
}
func TestNewUninstallerCanRemove105WithoutInstallingFirst(t *testing.T) {
	f, _, _ := upgradeFixture(t, true)
	f.fail = "reset-failed"
	removed, err := testConsole("y\n").uninstall(f.u)
	if err != nil || !removed {
		t.Fatal("standalone old-install recovery failed", removed, err)
	}
}

func TestUpgradeInContainerRewritesHardenedUnit(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	// 模拟 LXC 容器里装了加固版 unit（服务起不来），升级应换成
	// 容器版、daemon-reload 并重启生效，节点数据保留。
	inContainer = func() bool { return true }
	check := preserveFixtureFiles(t, []string{filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, "config.json"), filepath.Join(p.Data, "links.txt")})
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	check()
	unit, err := os.ReadFile(p.Unit)
	if err != nil || string(unit) != serviceUnitFor(true) {
		t.Fatal("unit not rewritten to container variant", err)
	}
	joined := strings.Join(f.commands, "\n")
	if !strings.Contains(joined, "daemon-reload") || !strings.Contains(joined, "restart "+unitName) {
		t.Fatal("daemon-reload/restart missing", f.commands)
	}
	if err := verifyOwnedInstallation(p); err != nil {
		t.Fatal(err)
	}
	// 再次升级 unit 已是容器版，不应再改动或重启。
	f.commands = nil
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range f.commands {
		if strings.HasPrefix(cmd, "restart") || cmd == "daemon-reload" {
			t.Fatal("unchanged unit touched service", cmd)
		}
	}
}

func TestUpgradeRecognizesManuallyStrippedUnit(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	// 用户已按提示手动删掉三行加固（ownership 摘要随之不符），
	// 升级仍应识别并完成，而不是报安装文件已变更。
	writeTestFile(t, p.Unit, []byte(serviceUnitFor(true)))
	inContainer = func() bool { return true }
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedInstallation(p); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeRewritesLegacyCredentialUnit(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	// 模拟 Debian 11 上旧版 LoadCredential unit 服务起不来
	// （226/NAMESPACE）：升级应识别旧 unit、重写为新版、
	// daemon-reload 并重启，节点数据保留。
	writeTestFile(t, p.Unit, []byte(legacyServiceUnit))
	f.active = false
	check := preserveFixtureFiles(t, []string{filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, "config.json"), filepath.Join(p.Data, "links.txt")})
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	check()
	unit, err := os.ReadFile(p.Unit)
	if err != nil || string(unit) != serviceUnitFor(false) {
		t.Fatal("legacy unit not rewritten", err)
	}
	if strings.Contains(string(unit), "LoadCredential") {
		t.Fatal("rewritten unit still uses LoadCredential")
	}
	joined := strings.Join(f.commands, "\n")
	if !strings.Contains(joined, "daemon-reload") || !f.active {
		t.Fatal("service not reloaded/started after unit rewrite", f.commands)
	}
	if err := verifyOwnedInstallation(p); err != nil {
		t.Fatal(err)
	}
}

// packagedCoreFixture 把合格新内核放进部署包并让 m.run 能执行它
// 的 version/check；现有内核为夹具 "core"，摘要与新内核不同。
func packagedCoreFixture(t *testing.T, m *Manager, pkg string) []byte {
	t.Helper()
	core := elfFixture("amd64")
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), core)
	hash := sha256.Sum256(core)
	previous := coreBinarySHA256["amd64"]
	coreBinarySHA256["amd64"] = hex.EncodeToString(hash[:])
	t.Cleanup(func() { coreBinarySHA256["amd64"] = previous })
	packaged := filepath.Join(pkg, "bin", "linux-amd64", "sing-box")
	original := m.run
	m.run = func(name string, args ...string) ([]byte, error) {
		if name == packaged {
			if len(args) == 1 && args[0] == "version" {
				return []byte("sing-box version " + coreVersion + "\n"), nil
			}
			if len(args) == 3 && args[0] == "check" {
				return nil, nil
			}
			t.Fatal("unexpected packaged core command", args)
		}
		return original(name, args...)
	}
	return core
}

func TestUpgradeReplacesCoreWithPackagedQualifiedCore(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	core := packagedCoreFixture(t, m, pkg)
	check := preserveFixtureFiles(t, []string{filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, "config.json"), filepath.Join(p.Data, "links.txt")})
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	check()
	installed, err := os.ReadFile(filepath.Join(p.App, "sing-box"))
	if err != nil || string(installed) != string(core) {
		t.Fatal("core not replaced with packaged qualified core", err)
	}
	if _, err = os.Lstat(filepath.Join(p.App, ".sing-box.old")); !os.IsNotExist(err) {
		t.Fatal("old core backup left after successful upgrade")
	}
	if err = verifyOwnedInstallation(p); err != nil {
		t.Fatal("ownership not updated for new core", err)
	}
	if !strings.Contains(strings.Join(f.commands, "\n"), "restart "+unitName) {
		t.Fatal("service not restarted after core replacement", f.commands)
	}
}

func TestUpgradeRestoresMissingCoreFromPackage(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	core := packagedCoreFixture(t, m, pkg)
	if err := os.Remove(filepath.Join(p.App, "sing-box")); err != nil {
		t.Fatal(err)
	}
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal("missing core hard-rejected despite packaged core", err)
	}
	installed, err := os.ReadFile(filepath.Join(p.App, "sing-box"))
	if err != nil || string(installed) != string(core) {
		t.Fatal("missing core not restored from package", err)
	}
	if err = verifyOwnedInstallation(p); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeIgnoresBadPackagedCoreWhenExistingQualified(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	// 现有内核合格（夹具摘要），包内是旧版残留内核：忽略继续升级。
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), elfFixture("amd64"))
	if err := upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(filepath.Join(p.App, "sing-box"))
	if err != nil || string(installed) != "core" {
		t.Fatal("qualified existing core replaced by bad packaged core", err)
	}
}

func TestUpgradeRepairsCorruptConfigFromState(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	writeTestFile(t, filepath.Join(p.Data, "config.json"), []byte("{broken"))
	original := m.run
	m.run = func(name string, args ...string) ([]byte, error) {
		if name == m.core && len(args) == 3 && args[2] == filepath.Join(p.Data, "config.json") {
			return []byte("FATAL decode config"), errors.New("invalid config")
		}
		return original(name, args...)
	}
	state, err := m.load()
	if err != nil {
		t.Fatal(err)
	}
	if err = upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal("corrupt config not repaired from state", err)
	}
	rendered, _ := render(state, m.listen)
	repaired, err := os.ReadFile(filepath.Join(p.Data, "config.json"))
	if err != nil || string(repaired) != string(rendered) {
		t.Fatal("config not re-rendered from state", err)
	}
	if err = verifyOwnedInstallation(p); err != nil {
		t.Fatal(err)
	}
}
