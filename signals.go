// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// errInterrupted 表示 apply/install/upgrade 期间收到 SIGINT/SIGTERM，
// 调用方应在检查点回滚后返回它；信号处理随后退出进程。
var errInterrupted = errors.New("操作被中断信号打断")

// interruptGuard 记录当前正在执行的事务及其回滚函数。收到信号时
// 先标记中断并等待事务自己在检查点回滚（避免与主流程并发改文件），
// 超时未完成才由信号处理直接执行回滚，随后退出。第二次信号立即退出。
type interruptGuard struct {
	cleanup     func() error
	done        chan struct{}
	interrupted atomic.Bool
}

var guardMu sync.Mutex
var currentGuard *interruptGuard

// interruptGrace 是等待事务自行回滚的最长时限，测试可调小。
var interruptGrace = 20 * time.Second

// exitProcess 供测试替换，避免真的退出测试进程。
var exitProcess = os.Exit

func registerInterrupt(cleanup func() error) func() {
	g := &interruptGuard{cleanup: cleanup, done: make(chan struct{})}
	guardMu.Lock()
	previous := currentGuard
	currentGuard = g
	guardMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			guardMu.Lock()
			if currentGuard == g {
				currentGuard = previous
			}
			guardMu.Unlock()
			close(g.done)
		})
	}
}

func activeGuard() *interruptGuard {
	guardMu.Lock()
	defer guardMu.Unlock()
	return currentGuard
}

// checkInterrupted 供事务在各步骤之间调用：已收到信号则返回
// errInterrupted，调用方走正常回滚路径。
func checkInterrupted() error {
	if g := activeGuard(); g != nil && g.interrupted.Load() {
		return errInterrupted
	}
	return nil
}

func interruptReceived(sig os.Signal) {
	code := 130 // 128+SIGINT
	if sig == syscall.SIGTERM {
		code = 143 // 128+SIGTERM
	}
	g := activeGuard()
	if g == nil {
		exitProcess(code)
		return
	}
	if g.interrupted.Swap(true) {
		// 第二次信号：不再等待，立即退出。
		exitProcess(code)
		return
	}
	fmt.Fprintln(os.Stderr, "\n收到中断信号，正在回滚未完成的操作…")
	select {
	case <-g.done:
	case <-time.After(interruptGrace):
		if g.cleanup != nil {
			_ = g.cleanup()
		}
	}
	exitProcess(code)
}

// installInterruptHandler 在进程启动时安装：菜单/输入期间 Ctrl+C
// 直接退出；事务期间先回滚再退出，不留下半成品。
func installInterruptHandler() {
	channel := make(chan os.Signal, 2)
	signal.Notify(channel, os.Interrupt, syscall.SIGTERM)
	go func() {
		for sig := range channel {
			go interruptReceived(sig)
		}
	}()
}
