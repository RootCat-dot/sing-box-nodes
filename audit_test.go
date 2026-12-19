package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIncompleteStateCannotEraseNodes(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"nodes":[]}`, `{"schema":1}`, `{"schema":1,"nodes":null}`} {
		m := &Manager{dir: t.TempDir(), run: func(string, ...string) ([]byte, error) {
			t.Fatal("service touched with incomplete state")
			return nil, nil
		}}
		path := filepath.Join(m.dir, "state.json")
		writeTestFile(t, path, []byte(body))
		if err := m.apply(State{Schema: 1, Nodes: []Node{}}); err == nil {
			t.Fatal("incomplete state accepted", body)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != body {
			t.Fatal("incomplete state overwritten", body, err)
		}
	}
}
func TestInvalidUUIDIsRejectedBeforeConfigChanges(t *testing.T) {
	node := sample(t, "vless", defaultSNI, 24443)
	for _, uuid := range []string{strings.Repeat("x", 36), "000000000000000000000000000000000000", "00000000-0000-0000-0000-00000000000g"} {
		node.UUID = uuid
		if validateNode(node) == nil {
			t.Fatal("invalid UUID accepted", uuid)
		}
	}
}
func TestRollbackRestoresExactFilesAndServiceState(t *testing.T) {
	service := newServiceFixture(t)
	m := &Manager{dir: t.TempDir(), core: "core-fixture", listen: "127.0.0.1"}
	state := State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}}
	if err := m.writeState(state); err != nil {
		t.Fatal(err)
	}
	if err := m.writeLinks(state); err != nil {
		t.Fatal(err)
	}
	config, err := render(state, m.listen)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(m.dir, "config.json"), append(config, []byte("\n\n ")...))
	check := preserveFixtureFiles(t, []string{filepath.Join(m.dir, "state.json"), filepath.Join(m.dir, "state.json.bak"), filepath.Join(m.dir, "config.json"), filepath.Join(m.dir, "links.txt")})
	service.active = true
	service.enabled = true
	restarts := 0
	m.run = func(name string, args ...string) ([]byte, error) {
		if name == "systemctl" && args[0] == "restart" {
			restarts++
			if restarts == 1 {
				return []byte("simulated startup output"), errors.New("startup failed")
			}
		}
		return service.run(name, args...)
	}
	state.Nodes = append(state.Nodes, sample(t, "vless", defaultSNI, 24443))
	if err = m.apply(state); err == nil || !strings.Contains(err.Error(), "simulated startup output") {
		t.Fatal("failed activation not reported with output tail", err)
	}
	check()
	if !service.active || !service.enabled {
		t.Fatal("rollback did not restore previously running/enabled service")
	}
	if _, err = os.Lstat(filepath.Join(m.dir, ".pending.json")); !os.IsNotExist(err) {
		t.Fatal("pending record left after rollback")
	}
}
func freshFixture(t *testing.T) (uninstallPaths, *Manager, string) {
	t.Helper()
	root := t.TempDir()
	p := uninstallPaths{App: filepath.Join(root, "app"), Data: filepath.Join(root, "data"), Unit: filepath.Join(root, "unit"), Launcher: filepath.Join(root, "sb")}
	pkg := filepath.Join(root, "package")
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), []byte("core"))
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "nodes"), []byte("manager"))
	m := &Manager{dir: p.Data, core: filepath.Join(p.App, "sing-box"), listen: "127.0.0.1"}
	m.run = func(name string, args ...string) ([]byte, error) {
		if filepath.Base(name) == "sing-box" {
			if len(args) > 0 && args[0] == "version" {
				return []byte("sing-box version " + coreVersion + "\n"), nil
			}
			if len(args) == 3 && args[0] == "check" && args[1] == "-c" {
				return nil, nil
			}
		}
		if name == "systemctl" && len(args) == 1 && args[0] == "daemon-reload" {
			return nil, nil
		}
		t.Fatal("unexpected fresh install command", name, args)
		return nil, nil
	}
	return p, m, pkg
}
func TestFreshInstallValidatesAndProducesOwnedEmptyInstallation(t *testing.T) {
	p, m, pkg := freshFixture(t)
	if err := installFresh(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedInstallation(p); err != nil {
		t.Fatal(err)
	}
	s, err := m.load()
	if err != nil || len(s.Nodes) != 0 {
		t.Fatal("invalid initial state", err)
	}
}
func TestFreshInstallFailureRemovesOnlyCreatedFiles(t *testing.T) {
	for _, kind := range []string{"core check", "service registration", "foreign unit race"} {
		t.Run(kind, func(t *testing.T) {
			p, m, pkg := freshFixture(t)
			original := m.run
			reloads := 0
			m.run = func(name string, args ...string) ([]byte, error) {
				if kind == "foreign unit race" && filepath.Base(name) == "sing-box" && args[0] == "version" {
					writeTestFile(t, p.Unit, []byte("foreign unit"))
				}
				if kind == "core check" && filepath.Base(name) == "sing-box" && args[0] == "check" {
					return nil, errors.New("invalid config")
				}
				if name == "systemctl" {
					reloads++
					if kind == "service registration" && reloads == 1 {
						return nil, errors.New("reload failure")
					}
				}
				return original(name, args...)
			}
			if err := installFresh(p, pkg, "amd64", m); err == nil {
				t.Fatal("expected install failure")
			}
			for _, path := range []string{p.App, p.Data, p.Launcher} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("installation residue", path, err)
				}
			}
			if kind == "foreign unit race" {
				data, err := os.ReadFile(p.Unit)
				if err != nil || string(data) != "foreign unit" {
					t.Fatal("foreign file changed")
				}
			} else if _, err := os.Lstat(p.Unit); !os.IsNotExist(err) {
				t.Fatal("unit residue", err)
			}
			if kind == "service registration" && reloads != 2 {
				t.Fatal("removed unit not refreshed", reloads)
			}
		})
	}
}
func TestUninstallDoesNotRequireLoadedUnitAfterDisable(t *testing.T) {
	f := newUninstallFixture(t)
	original := f.u.run
	disabled := false
	f.u.run = func(name string, args ...string) ([]byte, error) {
		if args[0] == "disable" {
			disabled = true
		}
		if disabled && args[0] == "show" {
			return nil, errors.New("unit not loaded")
		}
		return original(name, args...)
	}
	removed, err := testConsole("y\n").uninstall(f.u)
	if err != nil || !removed {
		t.Fatal("unloaded unit blocked cleanup", removed, err)
	}
}
func TestUpgradeAccepts106AndKeepsNodeIdentities(t *testing.T) {
	f, m, pkg := upgradeFixture(t, true)
	p := f.u.paths
	writeTestFile(t, filepath.Join(p.App, ".managed"), []byte("1.0.6\n"))
	data, err := os.ReadFile(filepath.Join(p.App, ".ownership.json"))
	if err != nil {
		t.Fatal(err)
	}
	var own ownership
	if err = json.Unmarshal(data, &own); err != nil {
		t.Fatal(err)
	}
	own.Version = "1.0.6"
	data, err = json.Marshal(own)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.App, ".ownership.json"), data)
	check := preserveFixtureFiles(t, []string{filepath.Join(p.Data, "state.json"), filepath.Join(p.Data, "config.json"), filepath.Join(p.Data, "links.txt")})
	if err = upgradeInstallation(p, pkg, "amd64", m); err != nil {
		t.Fatal(err)
	}
	check()
}
