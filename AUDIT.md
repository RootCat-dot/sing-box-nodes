# Sing-box 节点工具 1.0.9 检查报告

检查日期：2026-12-19。范围为 sing-box-nodes 仓库 1.0.9（未推送未发布）；未改动原 Web 面板和 Windows Mihomo 生成器。

## 修复与清理

| 项目 | 处理 |
|---|---|
| 不完整状态误判为空节点 | 拒绝缺少 schema、缺少 nodes、nodes 为 null 和空对象；原文件保持不变 |
| VLESS UUID 仅检查长度 | 补全十六进制及分隔符结构校验 |
| 节点变更失败时重新生成旧文件 | 改为恢复变更前配置、状态与链接的原始字节和权限 |
| 用节点数量猜测原运行状态 | 读取真实运行、自启状态，回滚不再意外启动之前停用的服务 |
| 新安装中断后有残留风险 | 记录本次创建文件、使用独占创建、仅移除自身文件和空目录；撤销服务文件后刷新 systemd |
| 停用 unit 后仍依赖其运行时缓存 | 停服前确认服务归属；停服后复核文件，避免 unit 退缓存再次阻断卸载 |
| 服务恢复错误被忽略 | 卸载中止恢复不完整时明确报告 |
| 重复快照和状态解析 | 统一文件快照恢复、服务状态读取、属性解析 |
| 跨项目构建依赖 | GPL 许可归本工具随源码提供，构建不再读取另一个项目目录 |
| 打包污染及中断风险 | 限定发布文件和目录，拒绝未知暂存内容；临时包完成后原子替换成品 |
| Debian 11 服务起不来（226/NAMESPACE） | 真根因为旧版 DynamicUser+LoadCredential 与 ProtectSystem=strict 在 systemd 247 上冲突（credentials 目录不在 mount namespace 内），KVM 非容器同样中招；新版 unit 去掉 DynamicUser/LoadCredential，root 直读 0600 配置（目录 0700），CapabilityBoundingSet 只留 CAP_NET_BIND_SERVICE + ProtectSystem=strict 只读文件系统 + NoNewPrivileges；旧 unit 仍可识别，升级自动重写并重启 |
| 容器内服务起不来 | 安装/升级检测容器环境（systemd-detect-virt，/proc 兜底），LXC 等容器内 unit 自动去掉 ProtectSystem/ProtectHome/PrivateTmp 三项 mount namespace 加固，非容器保持加固；升级同步更新 unit 并重启生效，手动删过三行的 unit 仍可识别 |
| 内核下载一致性 | 内核不再随包提供，install.sh 安装时下载官方 1.14.4 发行包并校验 SHA256，Go 层再以固定二进制摘要复核；上游源码地址记录于 release.json |
| 构建可复现 | tar/gzip 时间戳固定（SOURCE_DATE_EPOCH，默认 0），同输入两次构建的 Sing-box.tar.gz 逐字节一致；release.json 记录构建所用 Go 版本 |
| 版本/摘要同步校验 | build.py 校验 config.go 的 version/coreVersion 与 build.py 一致，amd64/arm64 的发行包与二进制摘要按架构绑定核对（互换即报错），教程/AUDIT 标题版本不漂移；缓存目录按 CORE 版本命名，不再硬编码 |
| 源码清单自动核对 | 仓库根目录 *.go/*.sh/*.py/*.md/*.txt、go.mod、LICENSE 与 build.py 的 SOURCES 比对，新增文件漏加清单或清单残留失效条目均构建报错 |
| 校验不被 -O 吞掉 | build.py/verify.py 关键路径去掉 assert 改显式检查抛错，python -O 下校验仍生效 |
| verify.py 子进程 | 全部子进程加 timeout；stop 超时后 kill 并回收，不泄漏进程 |
| 构建健壮性 | 上游 fetch 三次重试退避、.sha256 与教程副本原子写、旧版 release 暂存自动清理、.gitattributes 固定 LF 防 CRLF 打包、默认输出目录为仓库旁 dist/（--output-dir 可改） |
| CI 覆盖 | shellcheck + bash -n、py_compile、build.py --check-only、linux/amd64+arm64 交叉编译、发布包构建两次比对哈希并核对清单/体积上限/SHA256SUMS；actions 钉 commit SHA、permissions: contents: read、timeout-minutes、Go 版本固定 1.24.5 |

保留升级支持：1.0.5–1.0.8 -> 1.0.9，以及本版重复修复。保留现有 y/n 卸载、443 默认端口、SS2022 AES-128、SNI www.amd.com 和菜单编号。

## 验证

- 37 项顶层 Go 测试通过，覆盖节点生成、链接、非法输入、状态判断、精确回滚、新安装失败清理、升级保留数据及卸载失败路径。
- Windows amd64 与 Linux amd64 的 go vet 检查通过；Linux amd64 / arm64 发布程序成功交叉编译。
- install.sh、uninstall.sh 通过 bash -n 与 shellcheck（默认级别无告警）；CI 中同样执行。
- build.py、verify.py 通过 python3 -m py_compile；build.py --check-only 核对源码清单与版本/摘要绑定，摘要互换、版本漂移、漏加 SOURCES 三种负向用例均正确报错（含 python -O）。
- 官方 sing-box 1.14.4 检查生成配置；Mihomo -> sing-box -> 本机 HTTP 目标完成 VLESS Reality + Vision 与 SS2022 AES-128 实际转发。
- 发布包核对全部文件 SHA256、源码一致性、两个架构 ELF、脚本 LF / 执行权限及独立教程一致性；实际发布包清理清单以只读方式验证。1.0.9 构建包约 5.1MB，同输入连续构建两次哈希一致（可复现）。
- 实际 1.0.6 发布资产与本版内核、service unit 和 sb 入口核对，确认菜单升级不要求更换内核或重建节点。

常规测试中的发布包检查、配置导出用例分别通过专门流程执行；符号链接创建用例因 Windows 权限跳过。Linux 路径检查代码已审阅，但不能把这个跳过用例写成实机通过。

## 结果边界

用户提供的终端输出已证实 1.0.6 在实际 VPS 上升级与卸载成功。本次 1.0.9 的新增修改未再次访问真实 VPS 执行安装、升级或卸载；相关自动测试使用临时目录与模拟 systemctl，不调用用户服务器。

未承诺绝无 BUG。服务状态为本机进程检查，不代表防火墙、客户端和公网线路必然可用。卸载拒绝未知文件、自定义覆盖、符号链接和清理范围内挂载；不清空其他服务或共享系统日志。突然断电、磁盘故障和强制终止不属于完整事务保证。
