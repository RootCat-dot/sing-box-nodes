package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

func ignoreDisconnect() { signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE) }

// friendlyErrno 把常见 errno 译成中文提示。
func friendlyErrno(err error) (string, bool) {
	switch {
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return "磁盘空间不足，请清理磁盘后重试", true
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "权限不足，请确认以 root 运行且文件未被锁定", true
	case errors.Is(err, syscall.EROFS):
		return "文件系统为只读，无法写入", true
	case errors.Is(err, syscall.EFBIG):
		return "文件过大，超出文件系统限制", true
	}
	return "", false
}

func mountPoints() ([]string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountInfo(string(data))
}

// acquireLock 取得管理会话锁并把持有者 PID 写进锁文件；被拒时
// 提示持有者 PID，方便定位另一终端的菜单进程。
func acquireLock(path string) (func(), error) {
	// O_NOFOLLOW 拒绝预置符号链接，避免 root 对链接指向的任意文件加锁。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, friendlyError(err)
	}
	if info, e := f.Stat(); e != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("节点管理锁文件异常，已停止操作")
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := lockHolderPID(f)
		f.Close()
		if holder > 0 {
			return nil, fmt.Errorf("已有节点管理会话在运行（持有者 PID %d），请先退出另一终端的菜单", holder)
		}
		return nil, errors.New("已有节点管理会话在运行，请先退出另一终端的菜单")
	}
	// 写入本进程 PID；写失败不阻断（锁本身已生效）。
	if err = f.Truncate(0); err == nil {
		if _, err = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err == nil {
			f.Sync()
		}
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func lockHolderPID(f *os.File) int {
	data := make([]byte, 64)
	n, err := f.ReadAt(data, 0)
	if err != nil && n == 0 {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data[:n])))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// removeLockFile 只在能拿到锁（无人持有）时删除锁文件；当前会话正
// 持有锁时保留文件，避免删除后另一进程新建锁文件并发进入。
// /run 为 tmpfs，保留的锁文件重启后自动清除。
func removeLockFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
