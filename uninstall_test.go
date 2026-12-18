package main

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type uninstallFixture struct {
	u        *uninstaller
	commands []string
	active   bool
	enabled  bool
	fail     string
	dropin   string
}

func newUninstallFixture(t *testing.T) *uninstallFixture {
	t.Helper()
	base := t.TempDir()
	p := uninstallPaths{App: filepath.Join(base, "app"), Data: filepath.Join(base, "data"), Unit: filepath.Join(base, "unit"), Launcher: filepath.Join(base, "sb"), Package: filepath.Join(base, "package"), Archive: filepath.Join(base, "Sing-box.tar.gz"), Lock: filepath.Join(base, "lock")}
	for _, dir := range []string{p.App, p.Data} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{p.Unit: serviceUnit, p.Launcher: launcherBody, filepath.Join(p.App, ".managed"): version + "\n", filepath.Join(p.App, "nodes"): "manager", filepath.Join(p.App, "sing-box"): "core", filepath.Join(p.Data, "config.json"): "config", filepath.Join(p.Data, "state.json"): "identities", filepath.Join(p.Data, "links.txt"): "links", p.Lock: ""}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveOwnership(p); err != nil {
		t.Fatal(err)
	}
	f := &uninstallFixture{active: true, enabled: true}
	f.u = &uninstaller{paths: p, mounts: func() ([]string, error) { return nil, nil }}
	f.u.run = func(name string, args ...string) ([]byte, error) {
		if name != "systemctl" || len(args) == 0 {
			t.Fatalf("unexpected command %s %v", name, args)
		}
		f.commands = append(f.commands, strings.Join(args, " "))
		if args[0] != "daemon-reload" && (len(args) < 2 || args[1] != unitName) {
			t.Fatalf("unrelated service %v", args)
		}
		if args[0] == f.fail {
			return nil, errors.New("simulated command failure")
		}
		switch args[0] {
		case "show":
			return []byte("FragmentPath=" + p.Unit + "\nDropInPaths=" + f.dropin + "\n"), nil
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
		case "enable":
			f.enabled = true
		case "disable":
			f.enabled = false
		case "stop":
			f.active = false
		case "start":
			f.active = true
		}
		return nil, nil
	}
	return f
}
func (f *uninstallFixture) assertNoMutation(t *testing.T) {
	t.Helper()
	for _, cmd := range f.commands {
		switch strings.Fields(cmd)[0] {
		case "show", "is-active", "is-enabled":
		default:
			t.Fatalf("unexpected mutation %s", cmd)
		}
	}
	if _, err := os.Stat(filepath.Join(f.u.paths.Data, "state.json")); err != nil {
		t.Fatal("state lost", err)
	}
}
func TestUninstallNegativeConfirmationDoesNotMutate(t *testing.T) {
	inputs := []string{"n\n", "N\n", "\n", "yes\n", "UNINSTALL\n", "y", ""}
	for i, input := range inputs {
		t.Run(strings.ReplaceAll(input, "\n", "newline")+string(rune('A'+i)), func(t *testing.T) {
			f := newUninstallFixture(t)
			removed, err := (&console{reader: bufio.NewReader(strings.NewReader(input))}).uninstall(f.u)
			if err != nil || removed {
				t.Fatalf("unexpected result %v %v", removed, err)
			}
			f.assertNoMutation(t)
		})
	}
}
func TestUninstallRemovesManagedFilesWithoutCreatingBackup(t *testing.T) {
	f := newUninstallFixture(t)
	other := filepath.Join(filepath.Dir(f.u.paths.App), "foreign-website")
	if err := os.WriteFile(other, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := (&console{reader: bufio.NewReader(strings.NewReader("Y\r\n"))}).uninstall(f.u)
	if err != nil || !removed {
		t.Fatal(removed, err)
	}
	for _, file := range []string{f.u.paths.App, f.u.paths.Data, f.u.paths.Unit, f.u.paths.Launcher, f.u.paths.Lock} {
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Fatal("target remains", file, err)
		}
	}
	data, err := os.ReadFile(other)
	if err != nil || string(data) != "preserve" {
		t.Fatal("foreign file changed")
	}
	if f.active {
		t.Fatal("service still active")
	}
}
func TestUninstallPreflightRejectsForeignOrChangedTargets(t *testing.T) {
	cases := map[string]func(*testing.T, *uninstallFixture){
		"foreign launcher": func(t *testing.T, f *uninstallFixture) { os.WriteFile(f.u.paths.Launcher, []byte("foreign"), 0600) },
		"foreign unit":     func(t *testing.T, f *uninstallFixture) { os.WriteFile(f.u.paths.Unit, []byte("foreign"), 0600) },
		"changed binary": func(t *testing.T, f *uninstallFixture) {
			os.WriteFile(filepath.Join(f.u.paths.App, "nodes"), []byte("changed"), 0600)
		},
		"extra file": func(t *testing.T, f *uninstallFixture) {
			os.WriteFile(filepath.Join(f.u.paths.Data, "foreign"), []byte("foreign"), 0600)
		},
		"mount": func(t *testing.T, f *uninstallFixture) {
			f.u.mounts = func() ([]string, error) { return []string{f.u.paths.Data}, nil }
		},
		"nested mount": func(t *testing.T, f *uninstallFixture) {
			f.u.mounts = func() ([]string, error) { return []string{filepath.Join(f.u.paths.App, "sing-box")}, nil }
		},
		"mount read failure": func(t *testing.T, f *uninstallFixture) {
			f.u.mounts = func() ([]string, error) { return nil, errors.New("unavailable") }
		},
		"drop-in": func(t *testing.T, f *uninstallFixture) { f.dropin = "/run/systemd/system/override.conf" },
		"symlink": func(t *testing.T, f *uninstallFixture) {
			path := filepath.Join(f.u.paths.Data, "links.txt")
			os.Remove(path)
			if err := os.Symlink(f.u.paths.Launcher, path); err != nil {
				t.Skip("symlink not permitted", err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newUninstallFixture(t)
			change(t, f)
			if _, err := f.u.inspect(); err == nil {
				t.Fatal("unsafe preflight accepted")
			}
			f.assertNoMutation(t)
		})
	}
}
func TestUninstallFailureKeepsInstallation(t *testing.T) {
	for _, failure := range []string{"stop", "disable", "changed after check", "extra after check"} {
		t.Run(failure, func(t *testing.T) {
			f := newUninstallFixture(t)
			plan, err := f.u.inspect()
			if err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "extra after check":
				os.WriteFile(filepath.Join(f.u.paths.Data, "foreign"), []byte("new"), 0600)
			case "changed after check":
				os.WriteFile(filepath.Join(f.u.paths.Data, "links.txt"), []byte("changed"), 0600)
			default:
				f.fail = failure
			}
			if err = f.u.remove(plan); err == nil {
				t.Fatal("expected failure")
			}
			for _, file := range plan.Files {
				if _, e := os.Lstat(file.Path); e != nil {
					t.Fatal("file deleted on failure", file.Path, e)
				}
			}
			if !f.active {
				t.Fatal("existing active service not restored")
			}
			if failure == "extra after check" || failure == "changed after check" {
				for _, cmd := range f.commands {
					if strings.HasPrefix(cmd, "stop ") {
						t.Fatal("service stopped before validation")
					}
				}
			}
		})
	}
}
func TestMountInfoParsing(t *testing.T) {
	points, err := parseMountInfo("31 22 0:7 / /opt/with\\040space rw - tmpfs tmpfs rw\n")
	if err != nil || len(points) != 1 || points[0] != "/opt/with space" {
		t.Fatal(points, err)
	}
	for _, input := range []string{"", "bad input", "31 22 0:7 / relative rw - tmpfs tmpfs rw"} {
		if _, err := parseMountInfo(input); err == nil {
			t.Fatal("invalid mount info accepted")
		}
	}
}

func TestUninstallResetFailedErrorMustNotBlockRemoval(t *testing.T) {
	f := newUninstallFixture(t)
	f.fail = "reset-failed"
	removed, err := testConsole("y\n").uninstall(f.u)
	if err != nil || !removed {
		t.Fatal("bookkeeping error blocked uninstall", removed, err)
	}
	for _, file := range []string{f.u.paths.App, f.u.paths.Data, f.u.paths.Unit, f.u.paths.Launcher, f.u.paths.Lock} {
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Fatal("leftover", file, err)
		}
	}
	if f.active || f.enabled {
		t.Fatal("service resumed after successful uninstall")
	}
}
