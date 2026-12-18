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
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "仅支持 x86_64 / arm64 Linux" >&2; exit 1 ;;
esac
base_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$base_dir"
sha256sum --quiet -c SHA256SUMS
exec "$base_dir/bin/linux-$arch/nodes" uninstall "$@"
