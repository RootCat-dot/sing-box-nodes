#!/usr/bin/env bash
set -euo pipefail
if [ "$(id -u)" -ne 0 ]; then
  echo "请使用 root 运行：sudo bash uninstall.sh" >&2
  exit 1
fi
if [ "$#" -ne 0 ]; then
  echo "用法：bash uninstall.sh；卸载使用 y/n 确认" >&2
  exit 1
fi
# 先查操作系统再查架构，避免非 Linux 环境过架构关后报错难懂。
os_name="$(uname -s)"
if [ "$os_name" != "Linux" ]; then
  echo "仅支持 Linux（当前系统：$os_name），已取消卸载。" >&2
  exit 1
fi
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "仅支持 x86_64 / arm64 Linux" >&2; exit 1 ;;
esac
base_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$base_dir"
nodes_file="$base_dir/bin/linux-$arch/nodes"
if [ ! -f "$nodes_file" ]; then
  echo "未找到部署包管理程序：bin/linux-$arch/nodes" >&2
  echo "如果这是从源码仓库（git clone）根目录运行的，仓库里没有预编译的管理程序，不能直接卸载。" >&2
  echo "请改用 Release 部署包：下载 Sing-box.tar.gz 并核对 .sha256，解压后在 Sing-box 目录运行 bash uninstall.sh；或直接运行 sb uninstall。" >&2
  echo "下载地址：https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz" >&2
  exit 1
fi
# 部署包完整性校验只警告、不阻断：包损坏或 sha256sum 缺失
# 正是需要独立卸载入口尽力清理的场景，不能被校验门槛挡住。
# 但要明确告诉用户此时包内程序未经完整性验证。
if ! command -v sha256sum >/dev/null 2>&1; then
  echo "警告：缺少 sha256sum，跳过部署包完整性校验，直接尽力清理；包内管理程序未经完整性验证，请确认这是你自己的部署包。" >&2
elif [ ! -f SHA256SUMS ]; then
  echo "警告：部署包缺少 SHA256SUMS，跳过完整性校验，直接尽力清理；包内管理程序未经完整性验证，请确认这是你自己的部署包。" >&2
elif ! sha256sum --quiet -c SHA256SUMS; then
  echo "警告：部署包校验不一致（文件损坏或被修改），不阻断卸载，继续尽力清理；包内管理程序未经完整性验证，请确认这是你自己的部署包。" >&2
else
  echo "部署包校验通过。"
fi
if [ ! -x "$nodes_file" ]; then
  chmod +x "$nodes_file" 2>/dev/null || {
    echo "管理程序不可执行且无法修复权限：$nodes_file" >&2
    echo "请重新下载 Release 部署包后运行 bash uninstall.sh，或直接运行 sb uninstall。" >&2
    exit 1
  }
fi
exec "$nodes_file" uninstall
