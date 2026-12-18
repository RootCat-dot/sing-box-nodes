package main

import (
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
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), []byte("core"))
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
			if len(args) != 3 || args[0] != "check" || args[1] != "-c" || args[2] != filepath.Join(p.Data, "config.json") {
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
	for _, kind := range []string{"foreign launcher", "unknown version", "different core", "invalid config"} {
		t.Run(kind, func(t *testing.T) {
			f, m, pkg := upgradeFixture(t, true)
			p := f.u.paths
			switch kind {
			case "foreign launcher":
				writeTestFile(t, p.Launcher, []byte("other program"))
			case "unknown version":
				writeTestFile(t, filepath.Join(p.App, ".managed"), []byte("unknown"))
			case "different core":
				writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), []byte("different"))
			case "invalid config":
				original := m.run
				m.run = func(name string, args ...string) ([]byte, error) {
					if name == m.core {
						return nil, errors.New("invalid config")
					}
					return original(name, args...)
				}
			}
			check := preserveFixtureFiles(t, []string{filepath.Join(p.App, "nodes"), filepath.Join(p.App, ".managed"), filepath.Join(p.App, ".ownership.json"), filepath.Join(p.Data, "state.json")})
			if err := upgradeInstallation(p, pkg, "amd64", m); err == nil {
				t.Fatal("unsafe upgrade accepted")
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
