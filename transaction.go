package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type fileSnapshot struct {
	path   string
	data   []byte
	mode   os.FileMode
	exists bool
}

func captureFiles(paths ...string) ([]fileSnapshot, error) {
	result := make([]fileSnapshot, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			result = append(result, fileSnapshot{path: path})
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("文件类型异常，未修改：%s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		result = append(result, fileSnapshot{path: path, data: data, mode: info.Mode().Perm(), exists: true})
	}
	return result, nil
}

func restoreFiles(previous []fileSnapshot) error {
	var failures []error
	for _, item := range previous {
		info, err := os.Lstat(item.path)
		if err != nil && !os.IsNotExist(err) {
			failures = append(failures, err)
			continue
		}
		if err == nil && !info.Mode().IsRegular() {
			failures = append(failures, fmt.Errorf("恢复目标类型发生变化：%s", item.path))
			continue
		}
		if item.exists {
			failures = append(failures, atomicWrite(item.path, item.data, item.mode))
		} else if err == nil {
			if e := os.Remove(item.path); e != nil {
				failures = append(failures, friendlyError(e))
			} else {
				failures = append(failures, syncDir(filepath.Dir(item.path)))
			}
		}
	}
	return errors.Join(failures...)
}
