package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, file string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
}
func tarFixture(t *testing.T, file, prefix string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	names := []string{}
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: prefix + name, Mode: 0600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range []error{tw.Close(), gz.Close(), f.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
}
func addDeploymentFixture(t *testing.T, f *uninstallFixture) map[string][]byte {
	t.Helper()
	meta, _ := json.Marshal(map[string]string{"version": version, "core_version": coreVersion})
	// 内核不再随包提供：压缩包与摘要清单里没有 sing-box，部署目录里
	// 的 sing-box 是 install.sh 下载的，摘要须与官方内核二进制一致。
	coreHash := sha256.Sum256([]byte("core"))
	previous := coreBinarySHA256["amd64"]
	coreBinarySHA256["amd64"] = hex.EncodeToString(coreHash[:])
	t.Cleanup(func() { coreBinarySHA256["amd64"] = previous })
	files := map[string][]byte{"release.json": meta, "bin/linux-amd64/nodes": []byte("manager"), "install.sh": []byte("install"), "uninstall.sh": []byte("uninstall")}
	var sums strings.Builder
	for name, data := range files {
		hash := sha256.Sum256(data)
		sums.WriteString(hex.EncodeToString(hash[:]) + "  " + name + "\n")
	}
	files["SHA256SUMS"] = []byte(sums.String())
	for name, data := range files {
		writeTestFile(t, filepath.Join(f.u.paths.Package, filepath.FromSlash(name)), data)
	}
	writeTestFile(t, filepath.Join(f.u.paths.Package, "bin", "linux-amd64", "sing-box"), []byte("core"))
	tarFixture(t, f.u.paths.Archive, "Sing-box/", files)
	hash, err := digestFile(f.u.paths.Archive)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, f.u.paths.Archive+".sha256", []byte(hash+"  Sing-box.tar.gz\n"))
	writeTestFile(t, filepath.Join(filepath.Dir(f.u.paths.Archive), "Sing-box-教程.txt"), []byte("Sing-box 节点工具 "+version))
	return files
}
func TestUninstallCleansDeployment(t *testing.T) {
	f := newUninstallFixture(t)
	addDeploymentFixture(t, f)
	removed, err := (&console{reader: bufio.NewReader(strings.NewReader("y\n"))}).uninstall(f.u)
	if err != nil || !removed {
		t.Fatal(removed, err)
	}
	for _, file := range []string{f.u.paths.App, f.u.paths.Data, f.u.paths.Unit, f.u.paths.Launcher, f.u.paths.Package, f.u.paths.Archive, f.u.paths.Archive + ".sha256", f.u.paths.Lock, filepath.Join(filepath.Dir(f.u.paths.Archive), "Sing-box-教程.txt")} {
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Fatal("leftover", file, err)
		}
	}
}

// 部署目录/压缩包校验失败只跳过附加清理：核心文件照常卸载，
// 未识别的部署文件原样保留并汇总警告，不再整单取消。
func TestUninstallForeignDeploymentSkipsAdditionalCleanup(t *testing.T) {
	for _, kind := range []string{"unknown package file", "unknown empty directory", "changed package", "invalid archive", "changed directory after check"} {
		t.Run(kind, func(t *testing.T) {
			f := newUninstallFixture(t)
			addDeploymentFixture(t, f)
			if kind == "changed directory after check" {
				plan, err := f.u.inspect()
				if err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, filepath.Join(f.u.paths.Package, "foreign"), []byte("foreign"))
				if err = f.u.remove(plan); err == nil {
					t.Fatal("expected summary warning for leftover package dir")
				}
			} else {
				switch kind {
				case "unknown package file":
					writeTestFile(t, filepath.Join(f.u.paths.Package, "foreign"), []byte("foreign"))
				case "unknown empty directory":
					if err := os.Mkdir(filepath.Join(f.u.paths.Package, "foreign-dir"), 0700); err != nil {
						t.Fatal(err)
					}
				case "changed package":
					writeTestFile(t, filepath.Join(f.u.paths.Package, "install.sh"), []byte("changed"))
				case "invalid archive":
					writeTestFile(t, f.u.paths.Archive, []byte("unrelated archive"))
				}
				plan, err := f.u.inspect()
				if err != nil {
					t.Fatal("core uninstall blocked by deployment check", err)
				}
				if len(plan.Warnings) == 0 {
					t.Fatal("expected additional-cleanup warning")
				}
				removed, err := testConsole("y\n").uninstall(f.u)
				if err != nil || !removed {
					t.Fatal("core uninstall failed", removed, err)
				}
			}
			for _, file := range []string{f.u.paths.App, f.u.paths.Data, f.u.paths.Unit, f.u.paths.Launcher} {
				if _, err := os.Lstat(file); !os.IsNotExist(err) {
					t.Fatal("core leftover", file, err)
				}
			}
			if _, err := os.Lstat(f.u.paths.Package); err != nil {
				t.Fatal("foreign deployment directory was removed", err)
			}
		})
	}
}
func TestReleaseCleanupInventoryReadOnly(t *testing.T) {
	pkg, archive := os.Getenv("NODES_PACKAGE_QA"), os.Getenv("NODES_ARCHIVE_QA")
	if pkg == "" || archive == "" {
		t.Skip("release paths not requested")
	}
	f := newUninstallFixture(t)
	f.u.paths.Package = pkg
	f.u.paths.Archive = archive
	files, dirs, err := f.u.additionalCleanup()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 20 || len(dirs) < 3 {
		t.Fatal("incomplete real package inventory", len(files), len(dirs))
	}
	// Only inspect here. No stop, remove, or filesystem mutation of a release.
}
