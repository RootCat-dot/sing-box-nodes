// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type uninstallPaths struct{ App, Data, Unit, Launcher, Package, Archive, Lock string }

func installedPaths() uninstallPaths {
	return uninstallPaths{App: appDir, Data: dataDir, Unit: unitPath, Launcher: launcherPath, Package: "/root/Sing-box", Archive: "/root/Sing-box.tar.gz", Lock: "/run/lock/sing-box-nodes.lock"}
}

type ownership struct {
	Schema  int               `json:"schema"`
	Version string            `json:"version"`
	Hashes  map[string]string `json:"sha256"`
}

func digestFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func ownershipFiles(p uninstallPaths) map[string]string {
	return map[string]string{"nodes": filepath.Join(p.App, "nodes"), "sing-box": filepath.Join(p.App, "sing-box"), "unit": p.Unit, "launcher": p.Launcher}
}

func saveOwnership(p uninstallPaths) error {
	hashes := map[string]string{}
	for key, path := range ownershipFiles(p) {
		value, err := digestFile(path)
		if err != nil {
			return err
		}
		hashes[key] = value
	}
	data, err := json.MarshalIndent(ownership{Schema: 1, Version: version, Hashes: hashes}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(p.App, ".ownership.json"), data, 0600)
}

// Refuse links in every existing component, including the parent directories.
func plainPath(path string, missing bool) error {
	abs, err := filepath.Abs(path)
	if err != nil || abs != filepath.Clean(path) {
		return errors.New("清理路径必须是规范绝对路径")
	}
	for current := abs; ; current = filepath.Dir(current) {
		info, e := os.Lstat(current)
		if e != nil {
			if !missing || !os.IsNotExist(e) {
				return e
			}
		} else if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("路径包含符号链接，已取消：%s", current)
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	return nil
}
func parseMountInfo(raw string) ([]string, error) {
	var points []string
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || !strings.Contains(line, " - ") || !strings.HasPrefix(fields[4], "/") {
			return nil, errors.New("无法识别挂载信息，已取消")
		}
		points = append(points, decode.Replace(fields[4]))
	}
	return points, nil
}
func noNestedMounts(paths []string, mounts []string) error {
	for _, path := range paths {
		if path == "" {
			continue
		}
		for _, mount := range mounts {
			if mount == path || strings.HasPrefix(mount, path+string(os.PathSeparator)) {
				return fmt.Errorf("清理范围包含挂载点，已取消：%s", mount)
			}
		}
	}
	return nil
}
func fixedDirectory(path string, allowed []string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("预期目录不存在：%s", path)
	}
	wanted := map[string]bool{}
	for _, name := range allowed {
		wanted[name] = true
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		info, e := entry.Info()
		if e != nil {
			return e
		}
		if !wanted[entry.Name()] || !info.Mode().IsRegular() {
			return fmt.Errorf("发现未识别文件，未执行清理：%s", filepath.Join(path, entry.Name()))
		}
	}
	if len(entries) != len(allowed) {
		return fmt.Errorf("安装文件不完整，未执行清理：%s", path)
	}
	return nil
}

type uninstallFile struct {
	Path, Hash string
	Info       os.FileInfo
}
type uninstallPlan struct {
	Files           []uninstallFile
	Dirs            []string
	Active, Enabled bool
}
type uninstaller struct {
	paths  uninstallPaths
	run    commandRunner
	mounts func() ([]string, error)
}

func realUninstaller() *uninstaller { return &uninstaller{installedPaths(), command, mountPoints} }

func supportedInstallation(value string) bool {
	return value == "1.0.5" || value == "1.0.6" || value == version
}

func verifyOwnedInstallation(p uninstallPaths) error {
	for _, path := range []string{p.App, p.Data, p.Unit, p.Launcher} {
		if err := plainPath(path, false); err != nil {
			return err
		}
	}
	for _, path := range []string{p.Unit, p.Launcher} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("安装目标不是普通文件：%s", path)
		}
	}
	if err := fixedDirectory(p.App, []string{"nodes", "sing-box", ".managed", ".ownership.json"}); err != nil {
		return err
	}
	if err := fixedDirectory(p.Data, []string{"config.json", "state.json", "links.txt"}); err != nil {
		return err
	}
	if err := plainPath(p.Unit+".d", true); err != nil {
		return err
	}
	if entries, err := os.ReadDir(p.Unit + ".d"); err == nil && len(entries) > 0 {
		return errors.New("服务含自定义 drop-in，已取消卸载")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	marker, err := os.ReadFile(filepath.Join(p.App, ".managed"))
	if err != nil {
		return err
	}
	installed := strings.TrimSpace(string(marker))
	if !supportedInstallation(installed) {
		return errors.New("不是可识别的本工具安装")
	}
	metadata, err := os.ReadFile(filepath.Join(p.App, ".ownership.json"))
	if err != nil {
		return err
	}
	var own ownership
	if err = json.Unmarshal(metadata, &own); err != nil || own.Schema != 1 || own.Version != installed || len(own.Hashes) != 4 {
		return errors.New("安装摘要清单无效，已取消卸载")
	}
	for key, path := range ownershipFiles(p) {
		hash, e := digestFile(path)
		if e != nil {
			return e
		}
		if hash != own.Hashes[key] {
			return fmt.Errorf("安装文件已变更，未停止服务：%s", path)
		}
	}
	unit, err := os.ReadFile(p.Unit)
	if err != nil || string(unit) != serviceUnit {
		return errors.New("服务文件不属于当前工具，已取消卸载")
	}
	launcher, err := os.ReadFile(p.Launcher)
	if err != nil || string(launcher) != launcherBody {
		return errors.New("sb 命令不属于本工具，已取消卸载")
	}
	return nil
}
func (u *uninstaller) inspect() (uninstallPlan, error) {
	p := u.paths
	plan := uninstallPlan{}
	if err := verifyOwnedInstallation(p); err != nil {
		return plan, err
	}
	targets := []string{p.App, p.Data, p.Unit, p.Launcher, p.Package, p.Archive, p.Lock}
	mounts, err := u.mounts()
	if err != nil {
		return plan, err
	}
	if err = noNestedMounts(targets, mounts); err != nil {
		return plan, err
	}
	ordered := []string{p.Unit, p.Launcher}
	for _, name := range []string{"nodes", "sing-box", ".managed", ".ownership.json"} {
		ordered = append(ordered, filepath.Join(p.App, name))
	}
	for _, name := range []string{"config.json", "state.json", "links.txt"} {
		ordered = append(ordered, filepath.Join(p.Data, name))
	}
	sort.Strings(ordered)
	for _, path := range ordered {
		info, e := os.Lstat(path)
		if e != nil {
			return plan, e
		}
		if !info.Mode().IsRegular() {
			return plan, fmt.Errorf("清理目标不是普通文件：%s", path)
		}
		hash, e := digestFile(path)
		if e != nil {
			return plan, e
		}
		plan.Files = append(plan.Files, uninstallFile{Path: path, Hash: hash, Info: info})
	}
	extra, dirs, err := u.additionalCleanup()
	if err != nil {
		return plan, err
	}
	plan.Files = append(plan.Files, extra...)
	plan.Dirs = append([]string{p.App, p.Data}, dirs...)
	if info, e := os.Lstat(p.Unit + ".d"); e == nil && info.IsDir() {
		plan.Dirs = append(plan.Dirs, p.Unit+".d")
	}
	sort.Slice(plan.Dirs, func(i, j int) bool { return len(plan.Dirs[i]) > len(plan.Dirs[j]) })
	if err = u.serviceIdentity(); err != nil {
		return plan, err
	}
	plan.Active, plan.Enabled, err = serviceFlags(u.run)
	if err != nil {
		return plan, err
	}
	return plan, nil
}
func (u *uninstaller) serviceIdentity() error {
	output, err := u.run("systemctl", "show", unitName, "--property=FragmentPath", "--property=DropInPaths")
	if err != nil {
		return errors.New("无法确认 systemd 服务归属，已取消卸载")
	}
	values := properties(output)
	dropins, present := values["DropInPaths"]
	if values["FragmentPath"] != u.paths.Unit || !present || dropins != "" {
		return errors.New("systemd 实际服务或覆盖配置不匹配，已取消卸载")
	}
	return nil
}
func (u *uninstaller) recheck(plan uninstallPlan) error {
	allowed := map[string]bool{}
	for _, file := range plan.Files {
		allowed[file.Path] = true
	}
	for _, dir := range plan.Dirs {
		allowed[dir] = true
	}
	for _, dir := range plan.Dirs {
		if err := plainPath(dir, false); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !allowed[filepath.Join(dir, entry.Name())] {
				return fmt.Errorf("检查后新增了文件，已取消清理：%s", entry.Name())
			}
		}
	}
	for _, path := range []string{u.paths.App, u.paths.Data, u.paths.Unit, u.paths.Launcher} {
		if err := plainPath(path, false); err != nil {
			return err
		}
	}
	if err := fixedDirectory(u.paths.App, []string{"nodes", "sing-box", ".managed", ".ownership.json"}); err != nil {
		return err
	}
	if err := fixedDirectory(u.paths.Data, []string{"config.json", "state.json", "links.txt"}); err != nil {
		return err
	}
	mounts, err := u.mounts()
	if err != nil {
		return err
	}
	if err = noNestedMounts([]string{u.paths.App, u.paths.Data, u.paths.Unit, u.paths.Launcher, u.paths.Package, u.paths.Archive, u.paths.Lock}, mounts); err != nil {
		return err
	}
	for _, file := range plan.Files {
		if err := plainPath(file.Path, false); err != nil {
			return err
		}
		info, e := os.Lstat(file.Path)
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() || !os.SameFile(info, file.Info) {
			return errors.New("清理文件在检查后被替换，已取消")
		}
		hash, e := digestFile(file.Path)
		if e != nil {
			return e
		}
		if hash != file.Hash {
			return errors.New("清理文件在检查后发生变化，已取消")
		}
	}
	return nil
}
func (u *uninstaller) remove(plan uninstallPlan) error {
	if err := u.recheck(plan); err != nil {
		return err
	}
	if err := u.serviceIdentity(); err != nil {
		return err
	}
	var err error
	if wd, e := os.Getwd(); e == nil && u.paths.Package != "" && (wd == u.paths.Package || strings.HasPrefix(wd, u.paths.Package+string(os.PathSeparator))) {
		if err = os.Chdir(filepath.Dir(u.paths.Package)); err != nil {
			return err
		}
	}
	resume := func(cause error) error {
		autostart := "disable"
		if plan.Enabled {
			autostart = "enable"
		}
		_, e1 := u.run("systemctl", autostart, unitName)
		action := "stop"
		if plan.Active {
			action = "start"
		}
		_, e2 := u.run("systemctl", action, unitName)
		if errors.Join(e1, e2) != nil {
			return fmt.Errorf("%w；服务状态恢复未全部成功，可运行新版安装脚本修复", cause)
		}
		return cause
	}
	if _, err = u.run("systemctl", "stop", unitName); err != nil {
		return resume(errors.New("服务停止失败，未删除文件"))
	}
	output, _ := u.run("systemctl", "is-active", unitName)
	state := strings.TrimSpace(string(output))
	if state != "inactive" && state != "failed" {
		return resume(errors.New("服务尚未停止，未删除文件"))
	}
	if _, err = u.run("systemctl", "disable", unitName); err != nil {
		return resume(errors.New("取消自启失败，未删除文件"))
	}
	if err = u.recheck(plan); err != nil {
		return resume(err)
	}
	// Clearing bookkeeping is best effort. An already stopped/unloaded unit
	// may reject reset-failed; that does not mean stop or disable failed.
	u.run("systemctl", "reset-failed", unitName)
	// No recursive delete or shell expansion. Only the checked regular files
	// are removed; an unexpected file makes the final directory removal fail.
	for _, file := range plan.Files {
		if file.Path == u.paths.Lock {
			continue
		}
		if err = plainPath(file.Path, false); err != nil {
			return err
		}
		info, e := os.Lstat(file.Path)
		if e != nil || !info.Mode().IsRegular() || !os.SameFile(info, file.Info) {
			return errors.New("删除目标发生变化，已停止进一步清理")
		}
		hash, e := digestFile(file.Path)
		if e != nil || hash != file.Hash {
			return errors.New("删除目标内容发生变化，已停止进一步清理")
		}
		if err = os.Remove(file.Path); err != nil {
			return fmt.Errorf("清理中断：%w", err)
		}
	}
	for _, path := range plan.Dirs {
		if err = plainPath(path, false); err != nil {
			return err
		}
		if err = os.Remove(path); err != nil {
			return fmt.Errorf("目录未清空，已停止进一步清理：%w", err)
		}
	}
	if _, err = u.run("systemctl", "daemon-reload"); err != nil {
		return errors.New("文件已清理，但 systemd 刷新失败，请手动运行 systemctl daemon-reload")
	}
	if u.paths.Lock != "" {
		// 不删除当前会话仍持有的锁文件，防止另一进程并发进入。
		if err = removeLockFile(u.paths.Lock); err != nil {
			return err
		}
	}
	return nil
}
func (c *console) uninstall(u *uninstaller) (bool, error) {
	fmt.Print("将删除全部节点、配置及部署文件，不保留备份。确认卸载？[y/N]: ")
	line, err := c.reader.ReadString('\n')
	if err != nil || !strings.EqualFold(strings.TrimSpace(line), "y") {
		fmt.Println("已取消。")
		return false, nil
	}
	plan, err := u.inspect()
	if err != nil {
		return false, err
	}
	if err = u.remove(plan); err != nil {
		return false, err
	}
	fmt.Println("\x1b[32mUNINSTALLED\x1b[0m")
	return true, nil
}
