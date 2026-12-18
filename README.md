# sing-box-nodes — Sing-box 节点工具

> 非官方工具，与 SagerNet/sing-box 官方无关。内置的 sing-box 内核为官方发行版，未作修改。

独立 SSH 菜单，创建 VLESS Reality + Vision 或 SS2022（固定 AES-128）节点，支持命名、端口、连接 IP/域名、链接查看、删除、状态、重启与卸载。最多 128 个节点，共用一个独立 sing-box 进程。没有网页面板、订阅站、配额、到期或自动更新。

## 一键安装

VPS 上 root 执行一条命令（下载部署包、校验、解压、安装）：

```bash
cd /root && curl -fsSL -o Sing-box.tar.gz https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz && tar -xzf Sing-box.tar.gz && cd Sing-box && bash install.sh
```

部署包内置官方 sing-box Linux amd64/arm64 与原生管理程序，服务器无需安装 Python/Go/Node，不运行远程脚本，安装前自动校验 SHA256。需要 Debian 11+ / Ubuntu 22.04+、systemd 247+、root、Bash、tar 与 sha256sum。发行版过旧、Alpine/OpenRC、容器内无 systemd 环境不属于支持范围。

再次管理运行 `sb`，查看链接运行 `sb links`。教程详见同目录 `教程.txt`。

## 独立安装与文件

- 程序：`/opt/sing-box-nodes/`
- 配置、节点身份与链接：`/etc/sing-box-nodes/`，目录 0700，文件 0600，仅 root 读取。
- 服务：`sing-box-nodes.service`。systemd DynamicUser 运行内核，使用 LoadCredential 读取配置，仅保留绑定低端口的能力。
- 入口：`/usr/local/bin/sb`

现有 `/etc/sing-box`、`/opt/sing-box` 与 `sing-box.service` 不受修改。新端口会检查占用，不自动改系统防火墙、SSH、云安全组、系统 DNS 或 Caddy/Nginx，不接管已有网站端口。VLESS 和 SS2022 均默认 443，回车选用 443，也可手动输入 1–65535 的其他端口。端口被已有节点或系统进程占用时会提示重新输入，不会自动改成随机端口；两个节点不能共用同一监听端口。

配置先通过官方内核校验，随后启动独立服务并检查状态，失败按原字节恢复配置、状态与链接，并恢复此前的运行及自启状态。新增或删除节点需要重启这个独立进程，会短暂中断其现有连接。管理程序忽略 SSH 挂断信号，内核由 systemd 托管；仍建议使用直连 SSH 操作，避免电脑 TUN 把 SSH 绕回正在重启的节点。

新部署与升级共用一个 Sing-box.tar.gz。全新部署运行 `bash install.sh`；已有 1.0.5 / 1.0.6 安装可运行 `bash install.sh --upgrade`，默认安装入口也会自动识别并升级。升级更新管理程序和归属摘要，保留原内核、服务文件、节点配置、端口、SNI、密钥及链接。正常运行的服务不重启；有节点但服务停止或禁用时，尝试恢复运行和开机启动。操作失败尝试恢复原管理程序及服务状态。不能识别、被其他工具修改或配置无效的安装不会被覆盖。

恢复升级入口是为解决旧版卸载失败后无法部署的问题；无需先成功卸载旧版。当前支持 1.0.5 / 1.0.6 升级至 1.0.7，以及 1.0.7 重复运行修复。请先输入 0 退出其他管理菜单，以释放会话锁。

## 菜单与状态

创建节点的名称、地址、端口和 SNI 输入均支持 0 返回菜单；删除节点选择也支持 0 返回。SNI 检测失败可以回车就地重填，无需重新输入名称和端口。

菜单保留原编号：1 创建 VLESS、2 创建 SS2022、3 查看链接、4 删除节点、5 服务状态、7 重启、9 卸载、0 退出。日志和卸载预览入口已删除。

菜单 5 和 `sb status` 使用同一检查：绿色 `RUNNING`，红色 `STOPPED` / `ERROR`；没有节点时黄色 `NO NODES`，正常启停过程中黄色 `WAIT`。检查 systemd 服务加载、运行阶段、进程 PID 与节点状态，不打印原始 systemd 输出；崩溃重启中的服务不会显示正常。该检查表示本机进程状态，不代表远程客户端、防火墙和线路已经连通。

## 卸载

运行 `sb uninstall` 或菜单 9 卸载；输入 `y` 或 `Y` 并回车确认；`n`、回车、其他输入或输入中断均取消。没有预览或强制确认参数。

部署包还包含独立入口 `bash /root/Sing-box/uninstall.sh`，可在 sb 命令不可用时调用随包程序。它同样要求现有安装文件完整、归属校验通过。

卸载不生成备份。停止和禁用独立服务后，移除程序、全部节点配置和密钥、服务文件、sb 命令、管理锁文件，并清理已识别的 `/root/Sing-box/` 解压目录（含卸载脚本）、`/root/Sing-box.tar.gz` 及同名校验文件、`/root/Sing-box-教程.txt`。退出时显示绿色 `UNINSTALLED`。

`reset-failed` 仅用于尽力清理该服务的失败记录；服务停止并取消自启后，不再要求 systemd 继续缓存该 unit。运行状态清理返回失败不会阻止文件清理。停止服务、检查确已停止和禁用自启仍须成功。

内部归属检查继续拒绝未知文件、符号链接、清理范围内挂载点、摘要不匹配和自定义 systemd 覆盖；取消或检查失败不停止服务。停服或禁用失败不删除安装文件，并尝试恢复原服务状态。删除阶段失败会停止后续清理，不保证已删除文件自动恢复，也不再留恢复副本。

清理范围限于上述本工具路径。自行改名、移动到其他位置的部署副本不会全盘搜索删除。其他服务、网站、SSH、防火墙及系统共享 journal 日志不清除；系统历史日志由 journald 统一管理，不能用清空全机日志的方式卸载单个服务。

## 协议与客户端

VLESS 使用 X25519 Reality、8 字节 Short ID、随机 UUID 和 xtls-rprx-vision；SNI 可设置，创建时从 VPS 检查 TLS 1.3 可达性。Reality 无需申请本机域名证书；节点连接地址须实际指向本 VPS。

SS2022 固定使用 2022-blake3-aes-128-gcm，自动生成 16 字节密钥，采用标准 Base64。此工具为个人节点使用，每个节点一个独立密钥，不含旧面板的用户管理、共享入口多用户或流量统计。

输出的是节点分享链接，不是完整分流配置。可以粘贴到我们的 Mihomo 配置生成器（建议 1.3.6 或以上）导出 YAML，再导入 FlClash / Clash Verge。分流在客户端执行。VLESS 放行所选 TCP 端口；SS2022 放行所选 TCP+UDP 端口。

## 来源、构建与验证

管理程序及完整源码随包提供，GPL-3.0-or-later。随包官方内核未作修改，其许可与 v1.14.4 对应源码在 `licenses/`、`source/`。官方发行资产及对应源码 SHA256 固定于 build.py；release.json 与 SHA256SUMS 记录构建来源和文件摘要。文件摘要用于发现损坏，不是独立数字签名。

构建需要 Go 1.24+ 和 Python 3，运行 `python build.py --go PATH_TO_GO`，可通过 `--output-dir` 指定输出目录。首次构建需要下载官方发行文件；VPS 运行阶段使用随包文件。开发验证包括 Go 测试、实际发行包归属识别、状态与卸载失败路径、真实官方内核配置检查，以及 VLESS Reality + Vision、SS2022 AES-128 本机端到端代理转发。Reality 测试使用合成身份与公开 TLS 握手目标，不使用用户节点。回归测试覆盖 reset-failed 失败仍完成卸载、y/n 确认、1.0.5 升级保留节点、停用服务恢复及升级失败回滚。Windows 无 Linux systemd，不能将本机通过检查等同于已经在真实 VPS 完成部署或卸载。


## 1.0.7 检查结果

检查详情见 source/AUDIT.md（源码仓库中为同目录 AUDIT.md）。本次收尾修复不完整状态误判、配置失败回滚与原服务状态不一致、新安装中断清理不完整，以及停服后的 systemd 缓存依赖。补全 UUID 校验，合并重复文件快照和状态读取代码，移除跨项目构建依赖，并限制打包内容与原子生成部署包。
