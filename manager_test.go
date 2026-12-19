package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type serviceFixture struct {
	t               *testing.T
	active, enabled bool
	commands        []string
}

func newServiceFixture(t *testing.T) *serviceFixture { return &serviceFixture{t: t} }
func (f *serviceFixture) run(name string, args ...string) ([]byte, error) {
	f.commands = append(f.commands, name+" "+strings.Join(args, " "))
	if name != "systemctl" {
		return nil, nil
	}
	if len(args) < 2 || !strings.Contains(strings.Join(args, " "), unitName) {
		f.t.Fatal("unexpected unit", args)
	}
	switch args[0] {
	case "is-active":
		if f.active {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), errors.New("inactive")
	case "is-enabled":
		if f.enabled {
			return []byte("enabled\n"), nil
		}
		return []byte("disabled\n"), errors.New("disabled")
	case "restart", "start":
		f.active = true
	case "stop":
		f.active = false
	case "reset-failed":
	case "enable":
		f.enabled = true
	case "disable":
		f.enabled = false
	default:
		f.t.Fatal("unexpected action", args)
	}
	return nil, nil
}

func TestFailedActivationRestoresWorkingNodes(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{dir: dir, core: "core-fixture", listen: "127.0.0.1"}
	old := State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}}
	service := newServiceFixture(t)
	m.run = service.run
	if e := m.apply(old); e != nil {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	before = append(before, []byte("\n\n")...)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), before, 0600); err != nil {
		t.Fatal(err)
	}
	next := State{Schema: 1, Nodes: append(append([]Node{}, old.Nodes...), sample(t, "vless", "www.microsoft.com", 24443))}
	restarts := 0
	m.run = func(name string, args ...string) ([]byte, error) {
		if name == "systemctl" && args[0] == "restart" {
			restarts++
			if restarts == 1 {
				return nil, errors.New("simulated startup failure")
			}
		}
		return service.run(name, args...)
	}
	if e := m.apply(next); e == nil || !strings.Contains(e.Error(), "已恢复") {
		t.Fatal("failed activation not reported/restored")
	}
	after, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if string(before) != string(after) {
		t.Fatal("working config changed after failure")
	}
	s, e := m.load()
	if e != nil || len(s.Nodes) != 1 || s.Nodes[0].ID != old.Nodes[0].ID || restarts != 2 {
		t.Fatal("working state or service not restored")
	}
}
func TestInvalidConfigNeverRestartsService(t *testing.T) {
	m := &Manager{dir: t.TempDir(), core: "core-fixture", listen: "127.0.0.1"}
	called := 0
	m.run = func(name string, args ...string) ([]byte, error) {
		called++
		if name == "core-fixture" {
			return nil, errors.New("invalid config")
		}
		t.Fatal("service touched before validation")
		return nil, nil
	}
	e := m.apply(State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}})
	if e == nil || called != 1 {
		t.Fatal("validation failure did not stop activation")
	}
	if _, e = os.Stat(filepath.Join(m.dir, "config.json")); !os.IsNotExist(e) {
		t.Fatal("config written before validation")
	}
}
func TestDeleteLastNodeStopsOwnService(t *testing.T) {
	m := &Manager{dir: t.TempDir(), core: "core-fixture", listen: "127.0.0.1"}
	service := newServiceFixture(t)
	m.run = service.run
	if e := m.apply(State{Schema: 1, Nodes: []Node{sample(t, "ss2022", "", 25000)}}); e != nil {
		t.Fatal(e)
	}
	if e := m.apply(State{Schema: 1, Nodes: []Node{}}); e != nil {
		t.Fatal(e)
	}
	joined := strings.Join(service.commands, "\n")
	if !strings.Contains(joined, "systemctl stop "+unitName) || !strings.Contains(joined, "systemctl disable "+unitName) {
		t.Fatal("empty service left running")
	}
	for _, command := range service.commands {
		if strings.Contains(command, "systemctl") && !strings.Contains(command, unitName) {
			t.Fatal("unrelated service touched")
		}
	}
	links, _ := os.ReadFile(filepath.Join(m.dir, "links.txt"))
	if len(links) != 0 {
		t.Fatal("deleted credentials remain in link export")
	}
}
func TestTamperedStateIsPreserved(t *testing.T) {
	m := &Manager{dir: t.TempDir()}
	path := filepath.Join(m.dir, "state.json")
	os.WriteFile(path, []byte("not-json"), 0600)
	if _, e := m.load(); e == nil {
		t.Fatal("corrupt state accepted")
	}
	after, _ := os.ReadFile(path)
	if string(after) != "not-json" {
		t.Fatal("corrupt state overwritten")
	}
}

func TestFreshInstallRejectsExistingPathsWithoutChangingFiles(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "existing")
	if err := os.WriteFile(target, []byte("original content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := freshInstallPaths([]string{target}); err == nil {
		t.Fatal("existing install accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "original content" {
		t.Fatal("existing file changed")
	}
	if err = freshInstallPaths([]string{filepath.Join(root, "absent")}); err != nil {
		t.Fatal(err)
	}
}

func TestServiceUnitVariants(t *testing.T) {
	hardened := serviceUnitFor(false)
	if hardened != serviceUnit {
		t.Fatal("non-container unit must keep full hardening")
	}
	for _, line := range []string{"ProtectSystem=strict", "ProtectHome=yes", "PrivateTmp=yes"} {
		if !strings.Contains(hardened, line+"\n") {
			t.Fatal("hardened unit missing", line)
		}
	}
	container := serviceUnitFor(true)
	for _, line := range []string{"ProtectSystem", "ProtectHome", "PrivateTmp"} {
		if strings.Contains(container, line) {
			t.Fatal("container unit still has namespace hardening", line)
		}
	}
	for _, line := range []string{"NoNewPrivileges=yes", "CapabilityBoundingSet=CAP_NET_BIND_SERVICE", "ExecStart=/opt/sing-box-nodes/sing-box run -c /etc/sing-box-nodes/config.json"} {
		if !strings.Contains(container, line) {
			t.Fatal("container unit lost other hardening", line)
		}
	}
	// Debian 11 systemd 247 上 LoadCredential+ProtectSystem=strict
	// 会 226/NAMESPACE，新版 unit 两版都不得再出现。
	for _, unit := range []string{hardened, container} {
		for _, line := range []string{"LoadCredential", "DynamicUser", "CREDENTIALS_DIRECTORY", "AmbientCapabilities"} {
			if strings.Contains(unit, line) {
				t.Fatal("unit still uses credential mechanism broken on Debian 11", line)
			}
		}
	}
	if !recognizedServiceUnit(hardened) || !recognizedServiceUnit(container) {
		t.Fatal("both unit variants must be recognized")
	}
	// 旧版 LoadCredential unit（加固/容器）须仍可识别，升级才能
	// 自动重写、卸载才能清理。
	legacyContainer := strings.Replace(legacyServiceUnit, namespaceHardening, "", 1)
	if !recognizedServiceUnit(legacyServiceUnit) || !recognizedServiceUnit(legacyContainer) {
		t.Fatal("legacy unit variants must be recognized")
	}
	if recognizedServiceUnit(container + "# tampered\n") {
		t.Fatal("tampered unit recognized")
	}
	for _, line := range []string{"StartLimitIntervalSec=60", "StartLimitBurst=5", "LogRateLimitIntervalSec=30", "LogRateLimitBurst=1000"} {
		if !strings.Contains(hardened, line+"\n") || !strings.Contains(container, line+"\n") {
			t.Fatal("unit missing rate limit", line)
		}
	}
	// 加限流前的 unit（加固/容器）须仍可识别，升级才能重写。
	preLimitContainer := strings.Replace(preLimitServiceUnit, namespaceHardening, "", 1)
	if !recognizedServiceUnit(preLimitServiceUnit) || !recognizedServiceUnit(preLimitContainer) {
		t.Fatal("pre-limit unit variants must be recognized")
	}
}
