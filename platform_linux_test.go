package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLockWritesHolderPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := acquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(os.Getpid()) {
		t.Fatal("lock file does not contain holder PID", string(data), err)
	}
	if _, err = acquireLock(path); err == nil || !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
		t.Fatal("lock rejection does not name holder PID", err)
	}
	unlock()
	unlock, err = acquireLock(path)
	if err != nil {
		t.Fatal("lock not reacquirable after unlock", err)
	}
	unlock()
}
