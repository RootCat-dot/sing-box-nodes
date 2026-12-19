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
	"strconv"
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
	return fixedDirectoryOptional(path, allowed, nil)
}

// fixedDirectoryOptional 要求目录内文件集合为 required 加上
// optional 的子集：额外文件报错指明文件名，缺失文件逐个列出。
// state.json.bak/.pending.json 是新版才有的可选文件，旧安装
// 没有也必须能升级/卸载。
func fixedDirectoryOptional(path string, required, optional []string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("预期目录不存在：%s", path)
	}
	wanted := map[string]bool{}
	for _, name := range append(append([]string{}, required...), optional...) {
		wanted[name] = true
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, entry := range entries {
		info, e := entry.Info()
		if e != nil {
			return e
		}
		if !wanted[entry.Name()] || !info.Mode().IsRegular() {
			return fmt.Errorf("发现未识别文件，未执行操作：%s（如为自有临时文件残留请先重试，工具会自动清理；其他文件请确认后手动移走）", filepath.Join(path, entry.Name()))
		}
		present[entry.Name()] = true
	}
	var missing []string
	for _, name := range required {
		if !present[name] {
			missing = append(missing, filepath.Join(path, name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("安装文件不完整，缺少：%s", strings.Join(missing, "、"))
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
	// Warnings 记录预检中不阻断清理的问题（部署包校验失败、服务
	// 归属确认失败等），卸载结束时汇总报告。
	Warnings []string
}
type uninstaller struct {
	paths  uninstallPaths
	run    commandRunner
	mounts func() ([]string, error)
}

func realUninstaller() *uninstaller { return &uninstaller{installedPaths(), command, mountPoints} }

func supportedInstallation(value string) bool {
	return value == "1.0.5" || value == "1.0.6" || value == "1.0.7" || value == "1.0.8" || value == version
}

// parseVersion 解析 x.y.z 版本号供降级/过旧判断。
func parseVersion(value string) ([3]int, bool) {
	var result [3]int
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return result, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return result, false
		}
		result[i] = n
	}
	return result, true
}

func compareVersions(a, b string) int {
	va, oka := parseVersion(a)
	vb, okb := parseVersion(b)
	if !oka || !okb {
		return 0
	}
	for i := 0; i < 3; i++ {
		if va[i] != vb[i] {
			if va[i] < vb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// installationVersionError 对不支持的已安装版本给出明确说明：
// 降级写清双方版本，过旧/未知也指明出路。
func installationVersionError(installed string) error {
	if _, ok := parseVersion(installed); ok {
		if compareVersions(installed, version) > 0 {
			return fmt.Errorf("已安装版本 %s 高于本部署包版本 %s，不支持降级，未修改安装；请使用 %s 或更新版本的部署包", installed, version, installed)
		}
		return fmt.Errorf("已安装版本 %s 过旧，本版 %s 不支持直接升级，未修改安装；请先运行 nodes uninstall 卸载后全新安装（节点需重建）", installed, version)
	}
	return fmt.Errorf("不是可识别的本工具安装（版本标记为 %q）", installed)
}

func verifyOwnedInstallation(p uninstallPaths) error {
	return verifyOwned(p, false)
}

// verifyOwnedForUpgrade 是升级专用校验：内核缺失/损坏、config
// 缺失/损坏都允许进入升级修复流程（由升级逻辑替换内核、按
// state 重渲染 config），其余文件仍严格校验。
func verifyOwnedForUpgrade(p uninstallPaths) error {
	return verifyOwned(p, true)
}

func verifyOwned(p uninstallPaths, forUpgrade bool) error {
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
	appRequired := []string{"nodes", ".managed", ".ownership.json"}
	appOptional := []string{"sing-box"}
	if !forUpgrade {
		appRequired = append(appRequired, "sing-box")
		appOptional = nil
	}
	if err := fixedDirectoryOptional(p.App, appRequired, appOptional); err != nil {
		return err
	}
	dataRequired := []string{"state.json", "links.txt"}
	dataOptional := []string{stateBackupName, pendingName}
	if forUpgrade {
		dataOptional = append(dataOptional, "config.json")
	} else {
		dataRequired = append(dataRequired, "config.json")
	}
	if err := fixedDirectoryOptional(p.Data, dataRequired, dataOptional); err != nil {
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
		return installationVersionError(installed)
	}
	metadata, err := os.ReadFile(filepath.Join(p.App, ".ownership.json"))
	if err != nil {
		return err
	}
	var own ownership
	if err = json.Unmarshal(metadata, &own); err != nil || own.Schema != 1 || len(own.Hashes) != 4 {
		return errors.New("安装摘要清单无效，已取消操作")
	}
	if own.Version != installed {
		return fmt.Errorf("安装摘要清单版本 %s 与版本标记 %s 不一致，已取消操作", own.Version, installed)
	}
	unit, err := os.ReadFile(p.Unit)
	if err != nil || !recognizedServiceUnit(string(unit)) {
		return errors.New("服务文件不属于当前工具，已取消卸载")
	}
	for key, path := range ownershipFiles(p) {
		// 升级时内核缺失/损坏可修复替换，不在此硬拒；其摘要由
		// 升级逻辑与本版固定值/包内新内核比对决定。
		if forUpgrade && key == "sing-box" {
			continue
		}
		hash, e := digestFile(path)
		if e != nil {
			return e
		}
		// unit 允许在加固版与容器版之间切换：容器内手动删掉三行
		// namespace 加固后内容正好等于容器版，摘要与安装时记录
		// 不同也应识别；上面已确认内容是本工具的任一版本。
		if key == "unit" {
			continue
		}
		if hash != own.Hashes[key] {
			return fmt.Errorf("安装文件已变更，未停止服务：%s", path)
		}
	}
	launcher, err := os.ReadFile(p.Launcher)
	if err != nil || string(launcher) != launcherBody {
		return errors.New("sb 命令不属于本工具，已取消卸载")
	}
	return nil
}

// recognizableInstallation 判断残留是否确属本工具：.managed 版本标记、
// sb 启动器内容、unit 内容三者任一命中即可。严格校验失败时凭此
// 进入尽力清理，避免半残安装永远卸不掉；三者都不命中则拒绝，
// 不误删他人文件。
func recognizableInstallation(p uninstallPaths) bool {
	if marker, err := os.ReadFile(filepath.Join(p.App, ".managed")); err == nil && supportedInstallation(strings.TrimSpace(string(marker))) {
		return true
	}
	if launcher, err := os.ReadFile(p.Launcher); err == nil && string(launcher) == launcherBody {
		return true
	}
	if unit, err := os.ReadFile(p.Unit); err == nil && recognizedServiceUnit(string(unit)) {
		return true
	}
	return false
}

// inspect 生成尽力清理计划：严格校验或附加清理（部署包、压缩包、
// 服务归属）任一失败只记警告、不阻断核心文件清理。台湾 LXC 实测
// 曾因单步失败整单取消，sb 与 app 目录原样残留。
func (u *uninstaller) inspect() (uninstallPlan, error) {
	p := u.paths
	plan := uninstallPlan{}
	if err := verifyOwnedInstallation(p); err != nil {
		if !recognizableInstallation(p) {
			return plan, err
		}
		plan.Warnings = append(plan.Warnings, "安装校验未完全通过（"+err.Error()+"），将尽力清理已知文件")
	}
	targets := []string{p.App, p.Data, p.Unit, p.Launcher, p.Package, p.Archive, p.Lock}
	if mounts, err := u.mounts(); err != nil {
		plan.Warnings = append(plan.Warnings, "无法读取挂载信息："+err.Error())
	} else if err = noNestedMounts(targets, mounts); err != nil {
		plan.Warnings = append(plan.Warnings, err.Error())
	}
	ordered := []string{p.Unit, p.Launcher}
	for _, name := range []string{"nodes", "sing-box", ".managed", ".ownership.json"} {
		ordered = append(ordered, filepath.Join(p.App, name))
	}
	for _, name := range []string{"config.json", "state.json", "links.txt", stateBackupName, pendingName} {
		ordered = append(ordered, filepath.Join(p.Data, name))
	}
	// 已知模式临时残留一并清理，避免目录删不掉。
	for _, dir := range []string{p.App, p.Data} {
		if entries, e := os.ReadDir(dir); e == nil {
			for _, entry := range entries {
				if ownTempName(entry.Name()) || entry.Name() == ".sing-box.old" {
					ordered = append(ordered, filepath.Join(dir, entry.Name()))
				}
			}
		}
	}
	sort.Strings(ordered)
	for _, path := range ordered {
		info, e := os.Lstat(path)
		if e != nil {
			if !os.IsNotExist(e) {
				plan.Warnings = append(plan.Warnings, "无法检查 "+path+"："+e.Error())
			}
			continue
		}
		if !info.Mode().IsRegular() {
			plan.Warnings = append(plan.Warnings, "跳过非普通文件："+path)
			continue
		}
		hash, e := digestFile(path)
		if e != nil {
			plan.Warnings = append(plan.Warnings, "无法校验 "+path+"："+e.Error())
			continue
		}
		plan.Files = append(plan.Files, uninstallFile{Path: path, Hash: hash, Info: info})
	}
	if extra, dirs, err := u.additionalCleanup(); err != nil {
		// 部署目录/压缩包校验失败只跳过附加清理，不连累核心卸载。
		plan.Warnings = append(plan.Warnings, "部署文件附加清理跳过："+err.Error())
	} else {
		plan.Files = append(plan.Files, extra...)
		plan.Dirs = append(plan.Dirs, dirs...)
	}
	plan.Dirs = append([]string{p.App, p.Data}, plan.Dirs...)
	if info, e := os.Lstat(p.Unit + ".d"); e == nil && info.IsDir() {
		plan.Dirs = append(plan.Dirs, p.Unit+".d")
	}
	sort.Slice(plan.Dirs, func(i, j int) bool { return len(plan.Dirs[i]) > len(plan.Dirs[j]) })
	if err := u.serviceIdentity(); err != nil {
		plan.Warnings = append(plan.Warnings, err.Error())
	}
	active, enabled, err := serviceFlags(u.run)
	if err != nil {
		plan.Warnings = append(plan.Warnings, "无法读取服务状态："+err.Error())
	} else {
		plan.Active, plan.Enabled = active, enabled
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

// serviceProcessRunning 以 is-active 与 MainPID 双重确认服务
// 进程是否仍在运行。查询不到（unit 未加载等）且状态非 active
// 时视为未运行，避免半残安装卸不掉。
func (u *uninstaller) serviceProcessRunning() (bool, int, string) {
	output, _ := u.run("systemctl", "is-active", unitName)
	state := strings.TrimSpace(string(output))
	pid := 0
	if show, err := u.run("systemctl", "show", unitName, "--property=MainPID", "--property=ActiveState"); err == nil {
		values := properties(show)
		pid, _ = strconv.Atoi(values["MainPID"])
		if state == "" {
			state = values["ActiveState"]
		}
	}
	running := pid > 0 || state == "active" || state == "activating" || state == "reloading" || state == "deactivating"
	if state == "" {
		state = "未知"
	}
	return running, pid, state
}

// remove 尽力清理：服务停止/取消自启/单文件删除任一步失败只记
// 警告并继续其余清理，结束汇总。逐文件仍校验身份与摘要，检查后
// 被替换的文件跳过不删。返回的 error 非空表示有警告或残留，
// 调用方以核心路径是否消失判断卸载是否完成。
func (u *uninstaller) remove(plan uninstallPlan) error {
	var warnings []string
	warnings = append(warnings, plan.Warnings...)
	if err := u.serviceIdentity(); err != nil {
		warnings = append(warnings, err.Error())
	}
	if wd, e := os.Getwd(); e == nil && u.paths.Package != "" && (wd == u.paths.Package || strings.HasPrefix(wd, u.paths.Package+string(os.PathSeparator))) {
		if e = os.Chdir(filepath.Dir(u.paths.Package)); e != nil {
			warnings = append(warnings, "切换工作目录失败："+e.Error())
		}
	}
	// 先停服务并校验进程确实退出：进程仍在运行时不删文件、不报
	// 卸载完成（运行中二进制删掉后进程仍监听，节点继续可用，
	// 且文件没了就无法再走卸载流程）。stop 报错但进程已退出
	// （LXC 常见）则继续清理。
	if _, err := u.run("systemctl", "stop", unitName); err != nil {
		warnings = append(warnings, "服务停止命令报错，正在确认进程是否已退出")
	}
	if running, pid, state := u.serviceProcessRunning(); running {
		killHint := "systemctl kill " + unitName
		if pid > 0 {
			killHint += fmt.Sprintf(" 或 kill %d", pid)
		}
		warnings = append(warnings, fmt.Sprintf("节点服务进程仍在运行（状态 %s，PID %d），卸载未完成，文件已保留；请运行 %s 后重新运行 sb uninstall", state, pid, killHint))
		return errors.New(strings.Join(warnings, "；"))
	}
	if _, err := u.run("systemctl", "disable", unitName); err != nil {
		warnings = append(warnings, "取消自启失败，继续清理文件")
	}
	u.run("systemctl", "reset-failed", unitName)
	for _, file := range plan.Files {
		if file.Path == u.paths.Lock {
			continue
		}
		if err := plainPath(file.Path, false); err != nil {
			warnings = append(warnings, "跳过 "+file.Path+"："+err.Error())
			continue
		}
		info, e := os.Lstat(file.Path)
		if e != nil {
			if !os.IsNotExist(e) {
				warnings = append(warnings, "跳过 "+file.Path+"："+e.Error())
			}
			continue
		}
		if !info.Mode().IsRegular() || !os.SameFile(info, file.Info) {
			warnings = append(warnings, "跳过检查后被替换的文件："+file.Path)
			continue
		}
		if hash, e := digestFile(file.Path); e != nil || hash != file.Hash {
			warnings = append(warnings, "跳过检查后内容变化的文件："+file.Path)
			continue
		}
		if err := os.Remove(file.Path); err != nil {
			warnings = append(warnings, "删除失败 "+file.Path+"："+err.Error())
		}
	}
	for _, path := range plan.Dirs {
		if err := plainPath(path, false); err != nil {
			warnings = append(warnings, "跳过目录 "+path+"："+err.Error())
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			warnings = append(warnings, "目录未清空 "+path+"："+err.Error())
		}
	}
	if _, err := u.run("systemctl", "daemon-reload"); err != nil {
		warnings = append(warnings, "systemd 刷新失败，请手动运行 systemctl daemon-reload")
	}
	if u.paths.Lock != "" {
		if err := removeLockFile(u.paths.Lock); err != nil {
			warnings = append(warnings, "锁文件清理失败："+err.Error())
		}
	}
	// 删除后复查进程：仍在运行（如被 Restart 拉起）同样不算完成。
	if running, pid, state := u.serviceProcessRunning(); running {
		warnings = append(warnings, fmt.Sprintf("文件已清理但节点服务进程仍在运行（状态 %s，PID %d），卸载未完成；请运行 systemctl kill %s 后确认端口已释放", state, pid, unitName))
	}
	// 汇总残留：核心路径任一还在即卸载未完成。
	var remains []string
	for _, path := range []string{u.paths.Launcher, u.paths.App, u.paths.Data, u.paths.Unit} {
		if _, e := os.Lstat(path); e == nil {
			remains = append(remains, path)
		}
	}
	if len(remains) > 0 {
		warnings = append(warnings, "以下路径仍残留："+strings.Join(remains, "、"))
	}
	if len(warnings) > 0 {
		return errors.New(strings.Join(warnings, "；"))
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
	removeErr := u.remove(plan)
	// 以核心路径是否消失为准：有警告但 sb/app/data/unit 已清掉，
	// 仍算卸载完成并汇总警告；有残留才报失败。
	for _, path := range []string{u.paths.Launcher, u.paths.App, u.paths.Data, u.paths.Unit} {
		if _, e := os.Lstat(path); e == nil {
			return false, removeErr
		}
	}
	if removeErr != nil {
		fmt.Println("卸载警告：" + removeErr.Error())
	}
	fmt.Println("\x1b[32mUNINSTALLED\x1b[0m")
	return true, nil
}
