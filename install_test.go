package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// elfFixture 造一个最小的 64 位小端 ELF 头，e_machine 与架构对应。
func elfFixture(arch string) []byte {
	header := make([]byte, 64)
	copy(header, "\x7fELF")
	header[4] = 2
	header[5] = 1
	binary.LittleEndian.PutUint16(header[18:20], map[string]uint16{"amd64": 62, "arm64": 183}[arch])
	return header
}

func packageFixture(t *testing.T) string {
	t.Helper()
	pkg := t.TempDir()
	nodes := elfFixture("amd64")
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "nodes"), nodes)
	hash := sha256.Sum256(nodes)
	sums := hex.EncodeToString(hash[:]) + "  bin/linux-amd64/nodes\n"
	writeTestFile(t, filepath.Join(pkg, "SHA256SUMS"), []byte(sums))
	return pkg
}

func TestVerifyPackageCoreDownloadedSeparately(t *testing.T) {
	pkg := packageFixture(t)
	// 全新安装没有已下载内核时拒绝；升级可缺席。
	if err := verifyPackage(pkg, "amd64", true); err == nil || !strings.Contains(err.Error(), "install.sh") {
		t.Fatal("fresh install without downloaded core accepted", err)
	}
	if err := verifyPackage(pkg, "amd64", false); err != nil {
		t.Fatal("upgrade without packaged core rejected", err)
	}
	// 已下载内核摘要不符时拒绝，哪怕升级路径也一样。
	core := elfFixture("amd64")
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), core)
	if err := verifyPackage(pkg, "amd64", true); err == nil {
		t.Fatal("core with wrong digest accepted")
	}
	// 摘要与官方内核二进制一致时通过。
	hash := sha256.Sum256(core)
	previous := coreBinarySHA256["amd64"]
	coreBinarySHA256["amd64"] = hex.EncodeToString(hash[:])
	t.Cleanup(func() { coreBinarySHA256["amd64"] = previous })
	if err := verifyPackage(pkg, "amd64", true); err != nil {
		t.Fatal("verified downloaded core rejected", err)
	}
	// 包内文件被改动仍被摘要清单拦下。
	if err := os.WriteFile(filepath.Join(pkg, "bin", "linux-amd64", "nodes"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyPackage(pkg, "amd64", true); err == nil {
		t.Fatal("tampered package file accepted")
	}
}

func TestVerifyPackageForUpgradeToleratesBadPackagedCore(t *testing.T) {
	pkg := packageFixture(t)
	writeTestFile(t, filepath.Join(pkg, "bin", "linux-amd64", "sing-box"), elfFixture("amd64"))
	if err := verifyPackage(pkg, "amd64", false); err == nil {
		t.Fatal("strict verify accepted bad packaged core")
	}
	if err := verifyPackageForUpgrade(pkg, "amd64"); err != nil {
		t.Fatal("upgrade verify hard-rejected bad packaged core", err)
	}
}
