// Windows is used only for local tests, not for VPS deployment.
package main

import (
	"errors"
	"os"
)

func ignoreDisconnect()                  {}
func friendlyErrno(error) (string, bool) { return "", false }
func mountPoints() ([]string, error)     { return nil, errors.New("仅支持 Linux") }
func acquireLock(string) (func(), error) { return nil, errors.New("仅支持 Linux") }
func removeLockFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
