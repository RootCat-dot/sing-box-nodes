# sing-box-nodes — Sing-box 节点工具

> 非官方工具，与 SagerNet/sing-box 官方无关。安装时下载的 sing-box 内核为官方发行版，未作修改。

独立 SSH 菜单，创建 VLESS Reality + Vision 或 SS2022（固定 AES-128）节点，支持命名、端口、连接 IP/域名、链接查看、删除、状态、重启与卸载。最多 128 个节点，共用一个独立 sing-box 进程。没有网页面板、订阅站、配额、到期或自动更新。

## 一键安装

VPS 上 root 执行一条命令（下载部署包、核对 .sha256 校验和、解压、安装；带重试、连接超时和断点续传）：

```bash
cd /root && curl -fsSL --retry 3 --connect-timeout 10 -C - -o Sing-box.tar.gz https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz && curl -fsSL --retry 3 --connect-timeout 10 -o Sing-box.tar.gz.sha256 https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz.sha256 && sha256sum -c Sing-box.tar.gz.sha256 && tar --no-same-owner --no-same-permissions -xzf Sing-box.tar.gz && cd Sing-box && bash install.sh
```

直连 GitHub 慢或下不动时，用 gh-proxy 加速前缀版（部署包和 .sha256 都走加速，校验和仍会核对，加速源返回错误内容会被校验拦下）：

```bash
cd /root && curl -fsSL --retry 3 --connect-timeout 10 -C - -o Sing-box.tar.gz https://gh-proxy.com/https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz && curl -fsSL --retry 3 --connect-timeout 10 -o Sing-box.tar.gz.sha256 https://gh-proxy.com/https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz.sha256 && sha256sum -c Sing-box.tar.gz.sha256 && tar --no-same-owner --no-same-permissions -xzf Sing-box.tar.gz && cd Sing-box && bash install.sh
```

没有 curl 时用 wget 版（`-c` 断点续传，同样核对 .sha256）：

```bash
cd /root && wget -c --tries=3 --timeout=20 -O Sing-box.tar.gz https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz && wget --tries=3 --timeout=20 -O Sing-box.tar.gz.sha256 https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz.sha256 && sha256sum -c Sing-box.tar.gz.sha256 && tar --no-same-owner --no-same-permissions -xzf Sing-box.tar.gz && cd Sing-box && bash install.sh
```

若下载或 `sha256sum -c` 校验失败，多半是 /root 下留有旧版 Sing-box.tar.gz 残片被续传拼接（或残片已完整导致续传被服务器拒绝），删除 Sing-box.tar.gz 后重跑同一条命令即可，不要跳过校验。注意不要在 git clone 的源码仓库根目录直接运行 install.sh（仓库里没有预编译管理程序），要用上面的 Release 部署包，脚本也会给出中文提示。

已有安装升级同样一条命令（下载新部署包、核对校验和、解压、升级；也可把上面加速版/wget 版的最后一步换成 `bash install.sh --upgrade`，默认安装入口也会自动识别已有安装并升级）：

```bash
cd /root && curl -fsSL --retry 3 --connect-timeout 10 -C - -o Sing-box.tar.gz https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz && curl -fsSL --retry 3 --connect-timeout 10 -o Sing-box.tar.gz.sha256 https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz.sha256 && sha256sum -c Sing-box.tar.gz.sha256 && tar --no-same-owner --no-same-permissions -xzf Sing-box.tar.gz && cd Sing-box && bash install.sh --upgrade
```

部署包只有几 MB，内含 Linux amd64/arm64 原生管理程序，不再内置 sing-box 内核。全新安装时 install.sh 从 SagerNet 官方 GitHub Release 下载对应架构的 sing-box 1.14.4 发行包，校验 SHA256 后取出内核；升级时现有内核校验通过就保留、不下载，现有内核缺失或与固定 SHA256 不符时则下载校验通过的内核到部署包内，由升级程序替换。服务器无需安装 Python/Go/Node，不运行远程脚本。需要 Debian 11+ / Ubuntu 22.04+、systemd 247+、root、Bash、tar、awk、coreutils（sort/cut/mktemp/sha256sum/stat/sleep），以及 curl 或 wget（下载内核用）；install.sh 开头会统一检查依赖，缺什么一次列明。建议另装 util-linux 的 flock 做并发锁（缺失只警告、不阻断，但不要同时运行两个 install.sh）。磁盘请至少预留 200MB 可用空间（部署包几 MB + 内核发行包约 30MB + 解压出的内核 + 临时文件，小盘 NAT 机尤其注意）。下载内核时默认并发测速 GitHub 直连与 gh-proxy.com、ghfast.top、gh-proxy.org 三个加速源（Range 下载前 512KB 且单源上限 512KB，忽略 Range 的源不会全量下载；任一源速度超过 1MB/s 即提前选源，总等待约 6 秒），选最快源下载并显示进度；完整下载有 600 秒总超时和 64MB 大小上限，换源时复用同一临时文件断点续传，失败或 SHA256 校验不一致自动换下一个源；无论走哪个源都按固定 SHA256 校验（发行包与内核二进制双重校验）。只有 wget 时不测速，按加速源优先、直连最后的顺序尝试，同样带超时、重试和断点续传。也可指定加速前缀优先尝试：`GH_PROXY_PREFIX=https://gh-proxy.com/ bash install.sh`（只接受 https:// 前缀；指定源失败会自动回退默认多源）。发行版过旧、Alpine/OpenRC、容器内无 systemd 环境不属于支持范围。带 systemd 的 LXC/OpenVZ 等容器可安装：检测到容器时服务文件自动去掉需要 mount namespace 的 ProtectSystem/ProtectHome/PrivateTmp 加固（容器内会报 Failed to set up mount namespacing 导致服务起不来），其余加固保留。

再次管理运行 `sb`，查看链接运行 `sb links`。教程详见同目录 `教程.txt`。

## 独立安装与文件

- 程序：`/opt/sing-box-nodes/`
- 配置、节点身份与链接：`/etc/sing-box-nodes/`，目录 0700，文件 0600，仅 root 读取。
- 服务：`sing-box-nodes.service`。root 运行内核并直接读取 /etc/sing-box-nodes/config.json（0600、目录 0700，其他用户不可读），CapabilityBoundingSet 仅保留绑定低端口的能力，ProtectSystem=strict 使文件系统只读。旧版 DynamicUser+LoadCredential 在 Debian 11 的 systemd 247 上会因 credentials 目录不在 mount namespace 内报 226/NAMESPACE 起不来，已弃用；升级会自动重写旧服务文件并重启。
- 入口：`/usr/local/bin/sb`

现有 `/etc/sing-box`、`/opt/sing-box` 与 `sing-box.service` 不受修改。新端口会检查占用，不自动改系统防火墙、SSH、云安全组、系统 DNS 或 Caddy/Nginx，不接管已有网站端口。VLESS 和 SS2022 均默认 443，回车选用 443，也可手动输入 1–65535 的其他端口。端口被已有节点或系统进程占用时会提示重新输入，不会自动改成随机端口；两个节点不能共用同一监听端口。

配置先通过官方内核校验，随后启动独立服务并检查状态，失败按原字节恢复配置、状态与链接，并恢复此前的运行及自启状态。新增或删除节点需要重启这个独立进程，会短暂中断其现有连接。管理程序忽略 SSH 挂断信号，内核由 systemd 托管；仍建议使用直连 SSH 操作，避免电脑 TUN 把 SSH 绕回正在重启的节点。

新部署与升级共用一个 Sing-box.tar.gz。全新部署运行 `bash install.sh`；已有 1.0.5–1.0.8 安装可运行 `bash install.sh --upgrade`（一键命令见上），默认安装入口也会自动识别并升级。升级更新管理程序和归属摘要，保留节点配置、端口、SNI、密钥及链接；现有内核与本版固定 SHA256 一致时保留原内核，缺失或不一致时 install.sh 先下载校验通过的本版内核到部署包内，再由升级程序替换，不必卸载重装。服务文件仅在与当前环境不符时更新（如容器内去掉 namespace 加固、旧版 LoadCredential 服务文件换新版），此时运行中的服务会重启生效，其余情况不重启；有节点但服务停止或禁用时，尝试恢复运行和开机启动。操作失败尝试恢复原管理程序及服务状态。不能识别、被其他工具修改或配置无效的安装不会被覆盖。

恢复升级入口是为解决旧版卸载失败后无法部署的问题；无需先成功卸载旧版。当前支持 1.0.5–1.0.8 升级至 1.0.9，以及 1.0.9 重复运行修复。请先输入 0 退出其他管理菜单，以释放会话锁。

## 菜单与状态

创建节点时名称输入 q 返回菜单（名称可以是 0），地址、端口和 SNI 输入 0 返回菜单；删除节点选择也支持 0 返回，序号输错会重问。SNI 检测失败可以回车就地重填，无需重新输入名称和端口。

菜单：1 创建 VLESS、2 创建 SS2022、3 查看链接、4 删除节点、5 服务状态、6 查看日志、7 重启节点服务、8 启动/停止服务、9 卸载、0 退出。手动停止服务后，创建/删除节点不会擅自把服务拉起（保持停用并提示），用菜单 8 恢复；重启不改变开机自启设置。

菜单 5 和 `sb status` 输出中文多行状态：运行状态（绿色 `RUNNING` / 红色 `STOPPED`、`ERROR` / 黄色 `NO NODES`、`WAIT`）、开机自启、节点数量与端口、进程 PID。崩溃重启中的服务不会显示正常。该检查表示本机进程状态，不代表远程客户端、防火墙和线路已经连通。服务被 masked 时会给出解除指引。

## 卸载

运行 `sb uninstall` 或菜单 9 卸载；输入 `y` 或 `Y` 并回车确认；`n`、回车、其他输入或输入中断均取消。没有预览或强制确认参数。

部署包还包含独立入口 `bash /root/Sing-box/uninstall.sh`，可在 sb 命令不可用时调用包内管理程序。uninstall.sh 的部署包完整性校验只警告、不阻断卸载：缺少 sha256sum、缺少 SHA256SUMS 或校验不一致时都会明确警告包内程序未经完整性验证，然后继续尽力清理（包损坏正是需要独立卸载入口的场景）。现有安装只要仍可识别为本工具（版本标记、sb 启动器或服务文件任一命中）即可尽力清理。

卸载不生成备份。停止和禁用独立服务后，移除程序、全部节点配置和密钥、服务文件、sb 命令、管理锁文件，并清理已识别的 `/root/Sing-box/` 解压目录（含卸载脚本）、`/root/Sing-box.tar.gz` 及同名校验文件、`/root/Sing-box-教程.txt`。退出时显示绿色 `UNINSTALLED`。

卸载为尽力清理：停止服务、取消自启、部署包附加清理或单文件删除任一步失败只记录警告并继续其余清理，结束时汇总报告；核心路径（sb 命令、程序目录、配置目录、服务文件）清掉即显示 `UNINSTALLED` 并附警告，有残留则明确列出。检查后被替换或内容变化的文件跳过不删，未识别的部署文件原样保留；三处身份标记全不命中时拒绝卸载，避免误删他人文件。

清理范围限于上述本工具路径。自行改名、移动到其他位置的部署副本不会全盘搜索删除。其他服务、网站、SSH、防火墙及系统共享 journal 日志不清除；系统历史日志由 journald 统一管理，不能用清空全机日志的方式卸载单个服务。

## 协议与客户端

VLESS 使用 X25519 Reality、8 字节 Short ID、随机 UUID 和 xtls-rprx-vision；SNI 可设置，创建时从 VPS 检查 TLS 1.3 可达性。Reality 无需申请本机域名证书；节点连接地址须实际指向本 VPS。

SS2022 固定使用 2022-blake3-aes-128-gcm，自动生成 16 字节密钥，采用标准 Base64。此工具为个人节点使用，每个节点一个独立密钥，不含旧面板的用户管理、共享入口多用户或流量统计。

输出的是节点分享链接，不是完整分流配置。可以粘贴到我们的 Mihomo 配置生成器（建议 1.3.6 或以上）导出 YAML，再导入 FlClash / Clash Verge。分流在客户端执行。VLESS 放行所选 TCP 端口；SS2022 放行所选 TCP+UDP 端口。

## 来源、构建与验证

管理程序及完整源码随包提供，GPL-3.0-or-later。sing-box 内核为官方发行版，未作修改，许可在 `licenses/`；v1.14.4 对应源码不再随包提供，地址记录在 release.json（https://github.com/SagerNet/sing-box/tree/v1.14.4）。官方发行包与内核二进制 SHA256 固定于 build.py、install.sh 与 config.go，安装下载后逐级校验；release.json 与 SHA256SUMS 记录构建来源和包内文件摘要（内核不在包内，不在 SHA256SUMS 里，靠上述固定摘要校验）。文件摘要用于发现损坏，不是独立数字签名。

构建需要 Go 1.24+ 和 Python 3，运行 `python3 build.py --go PATH_TO_GO`，可通过 `--output-dir` 指定输出目录。构建需要下载官方发行文件核对摘要与许可（不打包内核）；VPS 全新安装时由 install.sh 下载官方内核。开发验证包括 Go 测试、实际发行包归属识别、状态与卸载失败路径、真实官方内核配置检查，以及 VLESS Reality + Vision、SS2022 AES-128 本机端到端代理转发。Reality 测试使用合成身份与公开 TLS 握手目标，不使用用户节点。回归测试覆盖 reset-failed 失败仍完成卸载、y/n 确认、1.0.5 升级保留节点、停用服务恢复及升级失败回滚。Windows 无 Linux systemd，不能将本机通过检查等同于已经在真实 VPS 完成部署或卸载。


## 1.0.9 检查结果

检查详情见 source/AUDIT.md（源码仓库中为同目录 AUDIT.md）。本次收尾修复不完整状态误判、配置失败回滚与原服务状态不一致、新安装中断清理不完整，以及停服后的 systemd 缓存依赖。补全 UUID 校验，合并重复文件快照和状态读取代码，移除跨项目构建依赖，并限制打包内容与原子生成部署包。
