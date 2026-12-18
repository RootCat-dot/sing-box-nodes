package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestServiceStatusIsSimpleAndDoesNotHideFailures(t *testing.T) {
	cases := []struct {
		name, active, sub, pid, result, want, color string
		nodes, queryFailure                         bool
	}{
		{"healthy", "active", "running", "123", "success", "RUNNING", "32", true, false},
		{"stopped", "inactive", "dead", "0", "success", "STOPPED", "31", true, false},
		{"failed", "failed", "failed", "0", "exit-code", "ERROR", "31", true, false},
		{"crash loop", "activating", "auto-restart", "0", "exit-code", "ERROR", "31", true, false},
		{"starting", "activating", "start", "0", "success", "WAIT", "33", true, false},
		{"no pid", "active", "running", "0", "success", "ERROR", "31", true, false},
		{"unexpected active", "active", "exited", "123", "success", "ERROR", "31", true, false},
		{"no nodes", "inactive", "dead", "0", "success", "NO NODES", "33", false, false},
		{"broken empty service", "failed", "failed", "0", "exit-code", "ERROR", "31", false, false},
		{"query error", "active", "running", "123", "success", "ERROR", "31", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{dir: t.TempDir()}
			s := State{Schema: 1, Nodes: []Node{}}
			if tc.nodes {
				s.Nodes = append(s.Nodes, sample(t, "ss2022", "", 25000))
			}
			if err := m.writeState(s); err != nil {
				t.Fatal(err)
			}
			m.run = func(name string, args ...string) ([]byte, error) {
				if name != "systemctl" || args[0] != "show" || args[1] != unitName {
					t.Fatal("unexpected command", name, args)
				}
				if tc.queryFailure {
					return nil, errors.New("unavailable")
				}
				return []byte("LoadState=loaded\nActiveState=" + tc.active + "\nSubState=" + tc.sub + "\nMainPID=" + tc.pid + "\nResult=" + tc.result + "\n"), nil
			}
			label, color, _ := m.serviceStatus()
			if label != tc.want || color != tc.color {
				t.Fatalf("got %s %s, want %s %s", label, color, tc.want, tc.color)
			}
		})
	}
}
func TestMissingStateCannotReplaceExistingConfig(t *testing.T) {
	dir := t.TempDir()
	before := []byte("existing important config")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), before, 0600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{dir: dir, run: func(string, ...string) ([]byte, error) {
		t.Fatal("service touched with missing state")
		return nil, nil
	}}
	if err := m.apply(State{Schema: 1, Nodes: []Node{}}); err == nil {
		t.Fatal("missing state silently replaced")
	}
	after, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || string(after) != string(before) {
		t.Fatal("config changed")
	}
}
func TestCLIRejectsRemovedOrAmbiguousCommands(t *testing.T) {
	for _, args := range [][]string{{"uninstall", "--preview"}, {"uninstall", "--yes"}, {"status", "extra"}, {"version", "extra"}, {"install"}, {"upgrade"}, {"unknown"}} {
		if validArguments(args) {
			t.Fatal("invalid args accepted", args)
		}
	}
	for _, args := range [][]string{nil, {"status"}, {"version"}, {"links"}, {"uninstall"}, {"install", "/root/Sing-box"}, {"upgrade", "/root/Sing-box"}} {
		if !validArguments(args) {
			t.Fatal("valid args rejected", args)
		}
	}
}
