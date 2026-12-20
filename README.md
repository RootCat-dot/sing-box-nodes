# sing-box-nodes — Sing-box 节点工具 v2.1.0

非官方工具，与 SagerNet/sing-box 官方无关。SSH 菜单创建 VLESS Reality + Vision 或 SS2022 节点，最多 128 个，共用一个独立 sing-box 进程。没有网页面板、订阅、配额或自动更新。

## 一键安装

VPS 上 root 执行一条命令：

```bash
cd /root && rm -rf Sing-box Sing-box.tar.gz Sing-box.tar.gz.sha256 && curl -fsSL --retry 3 --connect-timeout 10 -o Sing-box.tar.gz https://gh-proxy.com/https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz && curl -fsSL --retry 3 --connect-timeout 10 -o Sing-box.tar.gz.sha256 https://gh-proxy.com/https://github.com/RootCat-dot/sing-box-nodes/releases/latest/download/Sing-box.tar.gz.sha256 && sha256sum -c Sing-box.tar.gz.sha256 && tar --no-same-owner --no-same-permissions -xzf Sing-box.tar.gz && cd Sing-box && bash install.sh
```

**一条命令两种用途：** 没装过全新安装；装过覆盖升级（程序和内核更新，**节点数据保留**）。以后更新重跑这一条命令即可。

需要 Debian 11+ / Ubuntu 22.04+、systemd、root、curl。部署包几 MB；sing-box 内核安装时从官方 Release 多源测速下载并校验 SHA256。

## 使用

运行 `sb` 打开菜单：

1. 创建 VLESS Reality
2. 创建 SS2022
3. 查看节点链接（也可 `sb links`）
4. 删除节点
5. 服务状态（也可 `sb status`）
6. 查看日志
7. 重启节点服务
8. 启动/停止服务
9. 卸载
10. 查询 BBR（显示当前拥塞控制算法与默认队列）
11. 开启 BBR（写入 /etc/sysctl.conf 并生效）
0. 退出

## 卸载

菜单选 9，或运行 `sb uninstall`。删除全部节点、配置及部署文件，不保留备份。

文件位置：程序 `/opt/sing-box-nodes/`，配置与链接 `/etc/sing-box-nodes/`（仅 root 读取），服务 `sing-box-nodes.service`，命令 `/usr/local/bin/sb`。
