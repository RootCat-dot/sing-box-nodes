package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

func checksumList(data []byte) (map[string]string, error) {
	result := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		hash, name, ok := strings.Cut(line, "  ")
		decoded, err := hex.DecodeString(hash)
		if !ok || err != nil || len(decoded) != 32 || name == "" || name == "." || path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\:") || result[name] != "" {
			return nil, errors.New("部署包摘要清单无效")
		}
		result[name] = hash
	}
	return result, nil
}
func releaseIdentity(data []byte) error {
	var release struct {
		Version string `json:"version"`
		Core    string `json:"core_version"`
	}
	if json.Unmarshal(data, &release) != nil || release.Version != version || release.Core != coreVersion {
		return errors.New("无法确认部署文件归属，已取消卸载")
	}
	return nil
}

// Read an archive without extracting it. Only regular files and directories are
// accepted, with bounded metadata and total expanded size.
func archiveInventory(file string, prefix string) (map[string]string, map[string][]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	hashes := map[string]string{}
	small := map[string][]byte{}
	total := int64(0)
	for {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return nil, nil, errors.New("压缩包路径异常")
		}
		if h.Typeflag == tar.TypeDir {
			if prefix != "" && name != strings.TrimSuffix(prefix, "/") && !strings.HasPrefix(name, prefix) {
				return nil, nil, errors.New("压缩包目录异常")
			}
			continue
		}
		if h.Typeflag != tar.TypeReg || !strings.HasPrefix(name, prefix) {
			return nil, nil, errors.New("压缩包含未识别内容")
		}
		name = strings.TrimPrefix(name, prefix)
		if hashes[name] != "" || len(hashes) >= 2048 || h.Size < 0 {
			return nil, nil, errors.New("压缩包文件清单异常")
		}
		if h.Size > 1024*1024*1024-total {
			return nil, nil, errors.New("压缩包展开大小异常")
		}
		total += h.Size
		hash := sha256.New()
		capture := name == "SHA256SUMS" || name == "release.json"
		if capture {
			if h.Size > 1024*1024 {
				return nil, nil, errors.New("压缩包元数据过大")
			}
			data, err := io.ReadAll(io.TeeReader(reader, hash))
			if err != nil {
				return nil, nil, err
			}
			small[name] = data
		} else if _, err = io.Copy(hash, reader); err != nil {
			return nil, nil, err
		}
		hashes[name] = hex.EncodeToString(hash.Sum(nil))
	}
	// Drain gzip to verify its trailer as tar EOF can precede the gzip checksum.
	trailing, err := io.Copy(io.Discard, io.LimitReader(gz, 1024*1024+1))
	if err != nil {
		return nil, nil, err
	}
	if trailing > 1024*1024 {
		return nil, nil, errors.New("压缩包尾部数据异常")
	}
	return hashes, small, nil
}
func verifyPackageArchive(file string) error {
	hashes, small, err := archiveInventory(file, "Sing-box/")
	if err != nil {
		return err
	}
	if err = releaseIdentity(small["release.json"]); err != nil {
		return err
	}
	wanted, err := checksumList(small["SHA256SUMS"])
	if err != nil {
		return err
	}
	if len(hashes) != len(wanted)+1 {
		return errors.New("部署压缩包清单不匹配")
	}
	for name, hash := range wanted {
		if hashes[name] != hash {
			return fmt.Errorf("部署压缩包校验失败：%s", name)
		}
	}
	return nil
}
func optionalFile(file string) (*uninstallFile, error) {
	if err := plainPath(file, true); err != nil {
		return nil, err
	}
	info, err := os.Lstat(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("清理目标不是普通文件：%s", file)
	}
	hash, err := digestFile(file)
	if err != nil {
		return nil, err
	}
	return &uninstallFile{Path: file, Hash: hash, Info: info}, nil
}

func checkedTree(root string, wanted map[string]string) ([]uninstallFile, []string, error) {
	if err := plainPath(root, false); err != nil {
		return nil, nil, err
	}
	dirsAllowed := map[string]bool{".": true}
	for name := range wanted {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			dirsAllowed[dir] = true
		}
	}
	var files []uninstallFile
	var dirs []string
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			if !dirsAllowed[rel] {
				return fmt.Errorf("发现未识别目录：%s", file)
			}
			dirs = append(dirs, file)
			return nil
		}
		if wanted[rel] == "" {
			return fmt.Errorf("发现未识别文件：%s", file)
		}
		item, err := optionalFile(file)
		if err != nil {
			return err
		}
		if item == nil || item.Hash != wanted[rel] {
			return fmt.Errorf("文件校验失败：%s", file)
		}
		files = append(files, *item)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(files) != len(wanted) {
		return nil, nil, errors.New("待清理目录文件不完整")
	}
	return files, dirs, nil
}

func deploymentDirectory(root string) ([]uninstallFile, []string, error) {
	if root == "" {
		return nil, nil, nil
	}
	if err := plainPath(root, true); err != nil {
		return nil, nil, err
	}
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	list := filepath.Join(root, "SHA256SUMS")
	if err := plainPath(list, false); err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(list)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return nil, nil, errors.New("部署目录校验清单异常")
	}
	data, err := os.ReadFile(list)
	if err != nil {
		return nil, nil, err
	}
	wanted, err := checksumList(data)
	if err != nil {
		return nil, nil, err
	}
	hash := sha256.Sum256(data)
	wanted["SHA256SUMS"] = hex.EncodeToString(hash[:])
	// 内核由 install.sh 安装时下载进部署目录，不在包内摘要清单里。
	// 部署目录已由摘要清单+release.json 识别，内核文件（可能是
	// 旧版残留）按实际摘要参与清理，不因版本不同阻断附加清理。
	for arch := range coreBinarySHA256 {
		name := "bin/linux-" + arch + "/sing-box"
		if wanted[name] == "" {
			if digest, e := digestFile(filepath.Join(root, filepath.FromSlash(name))); e == nil {
				wanted[name] = digest
			}
		}
	}
	files, dirs, err := checkedTree(root, wanted)
	if err != nil {
		return nil, nil, err
	}
	metadata, err := os.ReadFile(filepath.Join(root, "release.json"))
	if err != nil {
		return nil, nil, err
	}
	if err = releaseIdentity(metadata); err != nil {
		return nil, nil, err
	}
	return files, dirs, nil
}
func (u *uninstaller) additionalCleanup() ([]uninstallFile, []string, error) {
	p := u.paths
	files, dirs, err := deploymentDirectory(p.Package)
	if err != nil {
		return nil, nil, err
	}
	if p.Archive != "" {
		archive, err := optionalFile(p.Archive)
		if err != nil {
			return nil, nil, err
		}
		if archive != nil {
			if err = verifyPackageArchive(p.Archive); err != nil {
				return nil, nil, err
			}
			files = append(files, *archive)
		}
		checksum, err := optionalFile(p.Archive + ".sha256")
		if err != nil {
			return nil, nil, err
		}
		if checksum != nil {
			data, err := os.ReadFile(checksum.Path)
			if err != nil {
				return nil, nil, err
			}
			fields := strings.Fields(string(data))
			if len(fields) != 2 || fields[1] != filepath.Base(p.Archive) {
				return nil, nil, errors.New("部署包摘要文件无效")
			}
			decoded, e := hex.DecodeString(fields[0])
			if e != nil || len(decoded) != 32 || (archive != nil && fields[0] != archive.Hash) {
				return nil, nil, errors.New("部署包摘要不匹配")
			}
			files = append(files, *checksum)
		}
		guide, err := optionalFile(filepath.Join(filepath.Dir(p.Archive), "Sing-box-教程.txt"))
		if err != nil {
			return nil, nil, err
		}
		if guide != nil {
			data, err := os.ReadFile(guide.Path)
			if err != nil {
				return nil, nil, err
			}
			if !strings.HasPrefix(string(data), "Sing-box 节点工具 ") {
				return nil, nil, errors.New("教程文件归属不匹配")
			}
			files = append(files, *guide)
		}
	}
	if p.Lock != "" {
		item, err := optionalFile(p.Lock)
		if err != nil {
			return nil, nil, err
		}
		if item != nil {
			// 锁文件内容为空或持有者 PID（一行数字）。
			data, e := os.ReadFile(item.Path)
			if e != nil {
				return nil, nil, e
			}
			content := strings.TrimSpace(string(data))
			if content != "" {
				if _, e := strconv.Atoi(content); e != nil {
					return nil, nil, errors.New("管理锁文件内容异常")
				}
			}
			files = append(files, *item)
		}
	}
	return files, dirs, nil
}
