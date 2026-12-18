package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Update the management program in place. Existing config, identities, links,
// core and service unit are never rewritten. Running proxies are not restarted.
func upgradeInstallation(p uninstallPaths, packageDir, arch string, m *Manager) error {
	if err := verifyOwnedInstallation(p); err != nil {
		return err
	}
	u := &uninstaller{paths: p, run: m.run}
	if err := u.serviceIdentity(); err != nil {
		return err
	}
	state, err := m.load()
	if err != nil {
		return err
	}
	coreHash, err := digestFile(filepath.Join(p.App, "sing-box"))
	if err != nil {
		return err
	}
	packageCoreHash, err := digestFile(filepath.Join(packageDir, "bin", "linux-"+arch, "sing-box"))
	if err != nil {
		return err
	}
	if coreHash != packageCoreHash {
		return errors.New("现有内核与本包不一致，未修改安装")
	}
	if _, err = m.run(m.core, "check", "-c", filepath.Join(p.Data, "config.json")); err != nil {
		return errors.New("现有节点配置校验失败，未修改安装")
	}
	active, enabled, err := serviceFlags(m.run)
	if err != nil {
		return err
	}
	newBinary, err := os.ReadFile(filepath.Join(packageDir, "bin", "linux-"+arch, "nodes"))
	if err != nil {
		return err
	}
	if len(newBinary) == 0 {
		return errors.New("部署包管理程序为空，未执行升级")
	}
	previous, err := captureFiles(filepath.Join(p.App, "nodes"), filepath.Join(p.App, ".managed"), filepath.Join(p.App, ".ownership.json"))
	if err != nil {
		return err
	}
	serviceTouched := false
	rollback := func(cause error) error {
		var failures []error
		failures = append(failures, restoreFiles(previous))
		if serviceTouched {
			action := "disable"
			if enabled {
				action = "enable"
			}
			_, e := m.run("systemctl", action, unitName)
			failures = append(failures, e)
			action = "stop"
			if active {
				action = "start"
			}
			_, e = m.run("systemctl", action, unitName)
			failures = append(failures, e)
		}
		if errors.Join(failures...) != nil {
			return fmt.Errorf("%w；恢复未全部成功，请保留当前部署包重试升级", cause)
		}
		return fmt.Errorf("%w；已恢复原管理程序，节点配置未修改", cause)
	}
	if err = atomicWrite(filepath.Join(p.App, "nodes"), newBinary, 0755); err != nil {
		return rollback(err)
	}
	if err = atomicWrite(filepath.Join(p.App, ".managed"), []byte(version+"\n"), 0600); err != nil {
		return rollback(err)
	}
	if err = saveOwnership(p); err != nil {
		return rollback(err)
	}
	if len(state.Nodes) > 0 {
		if !enabled {
			serviceTouched = true
			if _, err = m.run("systemctl", "enable", unitName); err != nil {
				return rollback(errors.New("恢复服务自启失败"))
			}
		}
		if !active {
			serviceTouched = true
			m.run("systemctl", "reset-failed", unitName)
			if _, err = m.run("systemctl", "start", unitName); err != nil {
				return rollback(errors.New("恢复节点服务失败"))
			}
			if m.pause != nil {
				m.pause()
			}
			output, e := m.run("systemctl", "is-active", unitName)
			if e != nil || strings.TrimSpace(string(output)) != "active" {
				return rollback(errors.New("节点服务恢复后未正常运行"))
			}
		}
	}
	fmt.Println("升级完成：" + version + "。已有节点、端口和密钥已保留。")
	return nil
}
