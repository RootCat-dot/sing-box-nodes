package main

import (
	"errors"
	"os"
	"os/signal"
	"syscall"
)

func ignoreDisconnect() { signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE) }
func mountPoints() ([]string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountInfo(string(data))
}
func acquireLock(path string) (func(), error) {
	// O_NOFOLLOW 拒绝预置符号链接，避免 root 对链接指向的任意文件加锁。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if info, e := f.Stat(); e != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("节点管理锁文件异常，已停止操作")
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("已有节点管理会话在运行，请先退出另一终端的菜单")
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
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
