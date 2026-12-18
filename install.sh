#!/usr/bin/env bash
set -euo pipefail
if [ "$(id -u)" -ne 0 ]; then
  echo "请使用 root 运行：sudo bash install.sh" >&2
  exit 1
fi
operation=install
if [ "$#" -eq 1 ] && [ "$1" = "--upgrade" ]; then
  operation=upgrade
elif [ "$#" -ne 0 ]; then
  echo "用法：bash install.sh [--upgrade]" >&2
  exit 1
fi
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "仅支持 x86_64 / arm64 Linux" >&2; exit 1 ;;
esac
base_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$base_dir"
if ! command -v sha256sum >/dev/null 2>&1; then
  echo "缺少 sha256sum（Debian/Ubuntu 的 coreutils 提供），无法校验部署包。" >&2
  exit 1
fi
echo "正在校验部署包…"
sha256sum --quiet -c SHA256SUMS
exec "$base_dir/bin/linux-$arch/nodes" "$operation" "$base_dir"
