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
# 先查操作系统再查架构，避免 macOS arm64 之类环境过架构关后
# 在后面报看不懂的错误。
os_name="$(uname -s)"
if [ "$os_name" != "Linux" ]; then
  echo "仅支持 Linux（当前系统：$os_name），已取消安装。" >&2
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
  echo "如果这是从源码仓库（git clone）根目录运行的，仓库里没有预编译的管理程序，不能直接安装。" >&2
  echo "请改用 Release 部署包：下载 Sing-box.tar.gz 并核对 .sha256，解压后在 Sing-box 目录运行 bash install.sh。" >&2
  echo "下载地址：https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz" >&2
  exit 1
fi
# 开头统一检查全部依赖，缺什么一次列明，避免下载到一半才
# 误报“所有下载源均失败”或“SHA256 不符”。
# sort/cut/mktemp/sha256sum/stat/sleep 由 coreutils 提供，
# awk 由 mawk/gawk 提供，tar 独立成包，curl 与 wget 至少其一。
missing_deps=()
for dep in awk sort cut mktemp tar sha256sum stat sleep; do
  if ! command -v "$dep" >/dev/null 2>&1; then
    missing_deps+=("$dep")
  fi
done
if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
  missing_deps+=("curl 或 wget（至少其一）")
fi
if [ "${#missing_deps[@]}" -ne 0 ]; then
  echo "缺少依赖：${missing_deps[*]}，无法安装。" >&2
  echo "Debian/Ubuntu 可先安装：apt-get update && apt-get install -y coreutils mawk tar curl" >&2
  echo "（没有 curl 时装 wget 也可以；装好后重新运行 bash install.sh。）" >&2
  exit 1
fi
# 指定加速前缀只接受 https://，拒绝明文 http 和写错的格式；
# 校验在做任何修改之前完成。指定源只是优先尝试，失败后仍会
# 自动回退到默认多源（见下面下载源列表），不会一条道走到黑。
gh_proxy_prefix=""
if [ -n "${GH_PROXY_PREFIX:-}" ]; then
  case "$GH_PROXY_PREFIX" in
    https://*) ;;
    *)
      echo "GH_PROXY_PREFIX 必须以 https:// 开头，例如：GH_PROXY_PREFIX=https://gh-proxy.com/ bash install.sh" >&2
      exit 1
      ;;
  esac
  prefix_rest="${GH_PROXY_PREFIX#https://}"
  case "$prefix_rest" in
    ""|/*|*" "*|*$'\t'*)
      echo "GH_PROXY_PREFIX 格式不正确，应为 https://主机[/路径]，例如：GH_PROXY_PREFIX=https://gh-proxy.com/ bash install.sh" >&2
      exit 1
      ;;
  esac
  gh_proxy_prefix="$GH_PROXY_PREFIX"
  while case "$gh_proxy_prefix" in */) true ;; *) false ;; esac; do
    gh_proxy_prefix="${gh_proxy_prefix%/}"
  done
fi
# 并发锁：下载阶段在管理程序的会话锁之前，两个 install.sh
# 同时跑会互踩临时文件与内核落位文件。用 flock 锁住整个
# 下载/校验阶段，exec 管理程序前释放（之后由管理程序自己的
# 会话锁接管）。flock 缺失或锁文件建不了时只警告不阻断，
# 但此时不要并发运行两个 install.sh。
lock_held=0
if command -v flock >/dev/null 2>&1; then
  lock_file="/run/lock/sing-box-nodes-install.lock"
  mkdir -p /run/lock 2>/dev/null || true
  if (exec 9>>"$lock_file") 2>/dev/null; then
    exec 9>>"$lock_file"
    if ! flock -n 9; then
      echo "另一个 install.sh 正在运行（安装或升级进行中），请等它结束后再试，不要同时运行两个。" >&2
      exit 1
    fi
    lock_held=1
  else
    echo "警告：无法创建并发锁文件 $lock_file，本次不加锁，请勿同时运行另一个 install.sh。" >&2
  fi
else
  echo "警告：缺少 flock（util-linux 提供），本次不加并发锁，请勿同时运行另一个 install.sh。" >&2
fi
if [ ! -f SHA256SUMS ]; then
  echo "部署包不完整：缺少 SHA256SUMS，无法校验完整性，已取消安装；请重新下载 Release 部署包。" >&2
  exit 1
fi
echo "正在校验部署包…"
if ! sha256sum --quiet -c SHA256SUMS; then
  echo "部署包校验失败（文件损坏或被修改），已取消安装；请删除后重新下载 Release 部署包并核对 .sha256。" >&2
  exit 1
fi

# sing-box 内核不再随部署包提供（包体积从约 57MB 降到几 MB），
# 全新安装时从 SagerNet 官方 GitHub Release 下载对应架构发行包，
# 校验 SHA256 后取出 sing-box 二进制放到包内 bin 目录。
# 升级时先看现有内核：与固定哈希一致就保留、不下载；缺失或
# 哈希不符（损坏/被替换/未来换内核版本）则同样下载校验通过的
# 内核到包内 bin 目录，交由升级程序替换现有内核。
# 下面的版本与摘要须与 build.py 的 CORE/ASSETS、config.go 的
# coreBinarySHA256 同步，build.py 构建时会核对。
core_version="1.14.4"
case "$arch" in
  amd64)
    archive_sha256="699a1b510aa4396b2176d32d1181920399ebf1e267835da6f3b598d0f7c24968"
    binary_sha256="1264361b5f8868c8768f7555d3e77e20118bf503c41ac08bb290a0d99056aa3a"
    ;;
  arm64)
    archive_sha256="436441f76ee2f7fe21b5b2d426d3cb261a480455a704865789ad533e4273ec26"
    binary_sha256="d953af885f11d6b547c21a3c0ffe70796963afc802fab959d548311002b4908a"
    ;;
esac
core_file="$base_dir/bin/linux-$arch/sing-box"
installed_core_file="/opt/sing-box-nodes/sing-box"
archive_file=""

file_hash_matches() {
  [ -f "$1" ] && [ ! -L "$1" ] &&
    [ "$(sha256sum "$1" | cut -d' ' -f1)" = "$2" ]
}
core_ready() {
  file_hash_matches "$core_file" "$binary_sha256"
}
installed_core_ready() {
  file_hash_matches "$installed_core_file" "$binary_sha256"
}
archive_ready() {
  [ -n "$archive_file" ] && [ -f "$archive_file" ] &&
    [ "$(sha256sum "$archive_file" | cut -d' ' -f1)" = "$archive_sha256" ]
}

# 清理上次被 kill -9 / 断电留下的临时下载目录与内核落位残片。
# 只在持有并发锁时清理，保证不会误删另一个正在运行的
# install.sh 的临时目录。
if [ "$lock_held" -eq 1 ]; then
  for stale in "$base_dir"/.download.*; do
    if [ -d "$stale" ] || [ -L "$stale" ]; then
      rm -rf -- "$stale"
    fi
  done
  rm -f -- "$core_file.tmp"
fi

need_download=0
if [ "$operation" = upgrade ] || [ -e /opt/sing-box-nodes/.managed ]; then
  if installed_core_ready; then
    echo "现有 sing-box 内核校验通过，升级保留现有内核，不下载。"
  elif core_ready; then
    echo "警告：现有内核缺失或与固定 SHA256 不符；部署包内已有校验通过的 sing-box $core_version 内核，将交由升级程序替换现有内核。" >&2
  else
    echo "警告：现有内核缺失或与固定 SHA256 不符，将下载 sing-box $core_version 内核到部署包内，供升级程序替换现有内核。" >&2
    need_download=1
  fi
elif core_ready; then
  echo "已下载的 sing-box $core_version 内核校验通过，跳过下载。"
else
  need_download=1
fi

if [ "$need_download" -eq 1 ]; then
  archive_name="sing-box-$core_version-linux-$arch.tar.gz"
  github_url="https://github.com/SagerNet/sing-box/releases/download/v$core_version/$archive_name"
  # 下载源：指定加速源（如有）优先，其后是 GitHub 直连与常用
  # 加速前缀；指定源失败会自动回退到默认多源。默认并发测速
  # 选最快，下载失败或校验不一致自动换下一个源。例如：
  #   GH_PROXY_PREFIX=https://gh-proxy.com/ bash install.sh
  # 无论走哪个源，发行包与内核二进制都按固定 SHA256 校验，
  # 加速源返回错误内容会被校验拦下并自动换源。
  source_names=()
  source_urls=()
  source_kinds=()
  add_source() {
    local existing
    for existing in "${source_urls[@]}"; do
      if [ "$existing" = "$2" ]; then
        return 0
      fi
    done
    source_names+=("$1")
    source_urls+=("$2")
    source_kinds+=("$3")
  }
  if [ -n "$gh_proxy_prefix" ]; then
    # 名称里不回显前缀本身，避免前缀含凭据时打到终端/日志里。
    add_source "指定加速源" "$gh_proxy_prefix/$github_url" specified
  fi
  add_source "GitHub 直连" "$github_url" direct
  add_source "gh-proxy.com" "https://gh-proxy.com/$github_url" accel
  add_source "ghfast.top" "https://ghfast.top/$github_url" accel
  add_source "gh-proxy.org" "https://gh-proxy.org/$github_url" accel
  # 临时目录建在包目录内：与目标同盘，内核可直接 rename 落位，
  # 不占可能很小的 /tmp（tmpfs），小内存 NAT 机更稳。
  tmp_dir="$(mktemp -d "$base_dir/.download.XXXXXX")"
  trap 'rm -rf "$tmp_dir"' EXIT
  archive_file="$tmp_dir/$archive_name"
  : >"$archive_file"
  echo "正在下载 sing-box $core_version 官方内核（linux-$arch）…"

  # 决定尝试顺序。curl 可用时并发 Range 下载前 512KB 测速，
  # 按速度从快到慢排序；测速失败的源排在后面仍会尝试（个别
  # 源不支持 Range 不代表不能完整下载）。测速不等满：任一源
  # 测速完成且速度超过 1MB/s 就提前结束并 kill 其余 probe，
  # 总等待上限约 6 秒。probe 同时带 --max-filesize 524288，
  # 忽略 Range 返回全文的源会被上限截断，不会把整份发行包
  # 下载四遍灌满小盘。
  order=()
  if command -v curl >/dev/null 2>&1 && [ "${#source_urls[@]}" -gt 1 ]; then
    echo "正在并发测速 ${#source_urls[@]} 个下载源（直连 + 加速源）…"
    pids=()
    for i in "${!source_urls[@]}"; do
      curl -sL --range 0-524287 --max-filesize 524288 \
        --connect-timeout 5 --max-time 6 \
        -o "$tmp_dir/probe.$i" \
        -w '%{speed_download} %{size_download} %{http_code}\n' \
        "${source_urls[$i]}" >"$tmp_dir/speed.$i" 2>/dev/null &
      pids+=($!)
    done
    # curl 的 -w 结果在结束时才写出，speed 文件非空即该 probe
    # 已完成（不能用 kill -0 判活：未 wait 的子进程是僵尸，
    # kill -0 对僵尸仍成功）。
    for ((attempt = 0; attempt < 30; attempt++)); do
      all_done=1
      fast_found=0
      for i in "${!source_urls[@]}"; do
        if [ ! -s "$tmp_dir/speed.$i" ]; then
          all_done=0
          continue
        fi
        speed=0 size=0 code=000
        read -r speed size code <"$tmp_dir/speed.$i" || true
        speed="${speed:-0}" size="${size:-0}" code="${code:-000}"
        case "$code" in 200|206) ;; *) continue ;; esac
        if [ "$size" -gt 0 ] 2>/dev/null &&
          awk -v speed="$speed" 'BEGIN { exit !(speed > 1048576) }'; then
          fast_found=1
        fi
      done
      if [ "$fast_found" -eq 1 ] || [ "$all_done" -eq 1 ]; then
        break
      fi
      sleep 0.2
    done
    for pid in "${pids[@]}"; do
      kill "$pid" 2>/dev/null || true
    done
    for pid in "${pids[@]}"; do
      wait "$pid" 2>/dev/null || true
    done
    ranked="$tmp_dir/ranked"
    : >"$ranked"
    for i in "${!source_urls[@]}"; do
      speed=0 size=0 code=000
      if [ -s "$tmp_dir/speed.$i" ]; then
        read -r speed size code <"$tmp_dir/speed.$i" || true
        speed="${speed:-0}" size="${size:-0}" code="${code:-000}"
      fi
      case "$speed" in ""|*[!0-9.]*) speed=0 ;; esac
      case "$code" in 200|206) ;; *) speed=0 ;; esac
      if [ "$size" -eq 0 ] 2>/dev/null; then speed=0; fi
      printf '%s %s\n' "$speed" "$i" >>"$ranked"
      if awk -v speed="$speed" 'BEGIN { exit !(speed > 0) }'; then
        awk -v name="${source_names[$i]}" -v speed="$speed" \
          'BEGIN { printf "  %s：%.0f KB/s\n", name, speed/1024 }'
      else
        echo "  ${source_names[$i]}：测速失败或未完成"
      fi
    done
    while read -r _speed idx; do
      order+=("$idx")
    done < <(sort -k1,1rn -k2,2n "$ranked")
  else
    # 只有 wget 时不做 Range 测速（wget 无等价的大小上限，
    # 忽略 Range 会全量下载），改按指定源、加速源优先、
    # GitHub 直连最后的顺序尝试，避免大陆机器先在直连上
    # 干等超时；失败仍自动换下一个源。
    echo "未检测到 curl，使用 wget：按加速源优先、GitHub 直连最后的顺序尝试…"
    for kind in specified accel direct; do
      for i in "${!source_urls[@]}"; do
        if [ "${source_kinds[$i]}" = "$kind" ]; then
          order+=("$i")
        fi
      done
    done
  fi

  # 完整下载：总超时 600 秒、大小上限 64MB（发行包约 30MB），
  # 防慢滴拖数小时和坏源灌满小盘。换源时复用同一临时文件
  # 断点续传（curl -C - / wget -c），最终以固定 SHA256 兜底
  # 校验：下载命令成功但校验不符说明内容整体不对，删掉残片
  # 换源从头下；下载中途失败则保留残片给下一个源续传。
  max_archive_bytes=67108864
  download_attempt() {
    # $1=源下标 $2=1 表示断点续传，0 表示从头下载
    if command -v curl >/dev/null 2>&1; then
      local curl_args=(
        -fL --progress-bar --connect-timeout 10
        --max-time 600 --max-filesize "$max_archive_bytes"
        --speed-limit 1024 --speed-time 30
      )
      if [ "$2" -eq 1 ]; then
        curl_args+=(-C -)
      fi
      # http_code 写到临时文件，供下面区分 416（残片续不上）
      # 与普通 HTTP 错误（如 404 时残片本身没问题）。
      curl "${curl_args[@]}" -o "$archive_file" \
        -w '%{http_code}\n' "${source_urls[$1]}" \
        >"$tmp_dir/download.http_code"
    else
      local wget_args=(
        --tries=2 --timeout=20 --waitretry=2
        -O "$archive_file"
      )
      if [ "$2" -eq 1 ]; then
        wget_args=(-c "${wget_args[@]}")
      fi
      # wget 没有总超时选项，有 timeout 命令时用它兜底 600 秒；
      # 也没有大小上限选项，超限在下载后检查并删除（见下）。
      if command -v timeout >/dev/null 2>&1; then
        timeout 600 wget "${wget_args[@]}" "${source_urls[$1]}"
      else
        wget "${wget_args[@]}" "${source_urls[$1]}"
      fi
    fi
  }
  downloaded=0
  for pos in "${!order[@]}"; do
    idx="${order[$pos]}"
    echo "正在从 ${source_names[$idx]} 下载内核…"
    case "${source_urls[$idx]}" in
      *"@"*)
        # URL 含凭据时不回显完整地址。
        echo "下载地址：${source_names[$idx]}（含凭据，已隐藏）"
        ;;
      *)
        echo "下载地址：${source_urls[$idx]}"
        ;;
    esac
    archive_size="$(stat -c %s "$archive_file" 2>/dev/null || echo 0)"
    if [ "$archive_size" -gt "$max_archive_bytes" ] 2>/dev/null; then
      echo "已下载残片超过 64MB 上限，疑似坏源内容，删除后从头下载…" >&2
      : >"$archive_file"
      archive_size=0
    fi
    resume=0
    if [ "$archive_size" -gt 0 ] 2>/dev/null; then
      resume=1
      echo "已有残片 $archive_size 字节，将断点续传。"
    fi
    retried_fresh=0
    while true; do
      dl_status=0
      : >"$tmp_dir/download.http_code"
      download_attempt "$idx" "$resume" || dl_status=$?
      dl_http_code=000
      read -r dl_http_code <"$tmp_dir/download.http_code" || true
      dl_http_code="${dl_http_code:-000}"
      echo "正在校验内核发行包 SHA256…"
      if archive_ready; then
        downloaded=1
        echo "已从 ${source_names[$idx]} 下载并校验通过。"
        break
      fi
      archive_size="$(stat -c %s "$archive_file" 2>/dev/null || echo 0)"
      if [ "$dl_status" -eq 0 ]; then
        echo "${source_names[$idx]} 返回的内容校验不一致（SHA256 不符），删除后换下一个源从头下载…" >&2
        : >"$archive_file"
        break
      fi
      if [ "$dl_status" -eq 63 ] ||
        { [ "$archive_size" -gt "$max_archive_bytes" ] 2>/dev/null; }; then
        echo "${source_names[$idx]} 返回的内容超过 64MB 上限，疑似坏源，删除残片换下一个源…" >&2
        : >"$archive_file"
        break
      fi
      # curl 33=服务器不支持 Range 续传，416=残片已大于远程
      # 文件续不上。先保留残片换其余源续传（别的源可能支持
      # Range）；已是最后一个源时才删残片在该源从头重试一次。
      # 普通 HTTP 错误（如 404）不删残片，直接换源续传。
      if [ "$resume" -eq 1 ] && [ "$retried_fresh" -eq 0 ] &&
        { [ "$dl_status" -eq 33 ] || [ "$dl_http_code" = "416" ]; }; then
        if [ "$pos" -lt "$((${#order[@]} - 1))" ]; then
          echo "${source_names[$idx]} 不支持断点续传或残片续不上，保留残片换下一个源续传…" >&2
          break
        fi
        echo "${source_names[$idx]} 不支持断点续传或残片已失效，删除残片从头重试该源…" >&2
        : >"$archive_file"
        resume=0
        retried_fresh=1
        continue
      fi
      echo "从 ${source_names[$idx]} 下载失败（退出码 $dl_status），保留残片换下一个源断点续传…" >&2
      break
    done
    if [ "$downloaded" -eq 1 ]; then
      break
    fi
  done
  if [ "$downloaded" -ne 1 ]; then
    echo "sing-box 内核下载失败：所有下载源均失败或校验不一致。" >&2
    echo "请检查 VPS 网络后重试；也可指定加速前缀（失败仍会自动回退默认多源）：GH_PROXY_PREFIX=https://gh-proxy.com/ bash install.sh" >&2
    exit 1
  fi
  # 只解压内核二进制（包内还有 libcronet 等大文件，小内存 NAT 机省空间）。
  # --no-same-owner/--no-same-permissions：root 解压不保留包内
  # 属主与权限位（含 setuid），解出后下面显式 chmod 0755。
  if ! tar --no-same-owner --no-same-permissions -xzf "$archive_file" \
      -C "$tmp_dir" "sing-box-$core_version-linux-$arch/sing-box"; then
    echo "sing-box 内核发行包解压失败，已取消安装。" >&2
    exit 1
  fi
  extracted="$tmp_dir/sing-box-$core_version-linux-$arch/sing-box"
  if [ ! -f "$extracted" ]; then
    echo "sing-box 内核发行包内容异常（未找到 sing-box 二进制），已取消安装。" >&2
    exit 1
  fi
  mkdir -p "$(dirname -- "$core_file")"
  chmod 0755 "$extracted"
  mv -f "$extracted" "$core_file.tmp"
  mv -f "$core_file.tmp" "$core_file"
  if ! core_ready; then
    echo "sing-box 内核二进制校验失败，已取消安装；请删除 $core_file 后重试。" >&2
    exit 1
  fi
  echo "sing-box $core_version 内核下载并校验完成。"
  # exec 不触发 EXIT trap，提前手动清理临时目录。
  rm -rf "$tmp_dir"
  trap - EXIT
fi
if [ "$lock_held" -eq 1 ]; then
  flock -u 9
  exec 9>&-
fi
exec "$nodes_file" "$operation" "$base_dir"
