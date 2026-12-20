// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func architecture() (string, error) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		return runtime.GOARCH, nil
	}
	return "", errors.New("仅支持 x86_64/amd64 和 aarch64/arm64")
}
func listenAddress() string {
	l, e := net.Listen("tcp", "[::]:0")
	if e == nil {
		l.Close()
		return "::"
	}
	return "0.0.0.0"
}

type console struct{ reader *bufio.Reader }

func (c *console) ask(label string) (string, error) {
	fmt.Print(label)
	value, err := c.reader.ReadString('\n')
	if len(value) > 4096 {
		return "", errors.New("输入过长，已取消")
	}
	trimmed := strings.TrimSpace(value)
	if err != nil {
		// 末行无换行（管道输入）时保留已读内容，下一次读取再报 EOF。
		if errors.Is(err, io.EOF) && trimmed != "" {
			return trimmed, nil
		}
		return "", err
	}
	return trimmed, nil
}
func (c *console) host(previous string) (string, error) {
	for {
		label := "节点连接 IP 或域名"
		if previous != "" {
			label += " [" + previous + "]"
		} else {
			label += " [回车向第三方查询公网 IP]"
		}
		value, err := c.field(label + ": ")
		if err != nil {
			return "", err
		}
		if value == "" {
			value = previous
		}
		if value == "" {
			// 查询会把本机出口 IP 暴露给第三方服务，先明确告知用户。
			fmt.Println("正在向第三方服务 api.ipify.org 查询本机公网 IP；如不想暴露，请手动填写 IP 或域名。")
			value = publicIP()
			if value != "" {
				fmt.Println("检测到连接地址：" + value)
			}
		}
		value = strings.Trim(strings.TrimSuffix(value, "."), "[]")
		if validHost(value) {
			if ip := net.ParseIP(value); ip != nil && !isPublicIP(ip) {
				fmt.Printf("警告：%s 是回环/内网地址，写进链接后公网客户端将无法连接（仅局域网内使用时才应填写）。\n", value)
				answer, err := c.field("确认仍使用此地址？输入 y 确认，回车重填，0 返回: ")
				if err != nil {
					return "", err
				}
				if !strings.EqualFold(answer, "y") {
					continue
				}
			}
			return value, nil
		}
		fmt.Println("请填写 IP 或域名，不要填写网址、账号或路径。")
	}
}
func publicIP() string {
	client := &http.Client{Timeout: 5 * time.Second}
	for _, endpoint := range []string{"https://api.ipify.org", "https://api64.ipify.org"} {
		resp, err := client.Get(endpoint)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 128))
		resp.Body.Close()
		ip := strings.TrimSpace(string(raw))
		if err == nil && resp.StatusCode == 200 && isPublicIP(net.ParseIP(ip)) {
			return ip
		}
	}
	return ""
}

// isPublicIP 只接受公网地址，拒绝私网、保留、文档与基准测试网段，
// 防止第三方返回异常地址被写入节点链接。
func isPublicIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range []string{
		"0.0.0.0/8", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"100::/64", "2001:db8::/32",
	} {
		_, network, err := net.ParseCIDR(prefix)
		if err == nil && network.Contains(ip) {
			return false
		}
	}
	return true
}
func portFree(port int, udp bool) bool {
	address := net.JoinHostPort(listenAddress(), strconv.Itoa(port))
	tcp, err := net.Listen("tcp", address)
	if err != nil {
		return false
	}
	defer tcp.Close()
	if udp {
		packet, e := net.ListenPacket("udp", address)
		if e != nil {
			return false
		}
		packet.Close()
	}
	return true
}
func (c *console) create(m *Manager, protocol string) error {
	s, err := m.load()
	if err != nil {
		return err
	}
	if len(s.Nodes) >= 128 {
		return errors.New("最多 128 个节点")
	}
	fmt.Println("创建节点（名称处 q 返回，其余 0 返回）")
	baseName := "VLESS Reality"
	if protocol == "ss2022" {
		baseName = "SS2022"
	}
	name := baseName
	for suffix := 2; ; suffix++ {
		found := false
		for _, n := range s.Nodes {
			found = found || n.Name == name
		}
		if !found {
			break
		}
		name = fmt.Sprintf("%s %d", baseName, suffix)
	}
	for {
		value, e := c.ask("节点名称 [" + name + "]（q 返回）: ")
		if e != nil {
			return e
		}
		if strings.EqualFold(value, "q") {
			return errBack
		}
		if value == "0" {
			fmt.Println("名称不能为「0」（0 在本工具中表示返回）；直接回车使用默认名称，或输入其他名称，输入 q 返回。")
			continue
		}
		if value == "" {
			value = name
		}
		duplicate := false
		for _, n := range s.Nodes {
			duplicate = duplicate || n.Name == value
		}
		if validName(value) && !duplicate {
			name = value
			break
		}
		fmt.Println("名称需为 1–128 字符，不能重复、包含逗号或使用 GLOBAL 等保留名称。")
	}
	previous := ""
	if len(s.Nodes) > 0 {
		previous = s.Nodes[len(s.Nodes)-1].Host
	}
	host, err := c.host(previous)
	if err != nil {
		return err
	}
	port, err := c.port(s, protocol == "ss2022", portFree)
	if err != nil {
		return err
	}
	extra := ""
	if protocol == "vless" {
		extra, err = c.sni(checkRealitySNI)
		if err != nil {
			return err
		}
	}

	node, err := newNode(protocol, name, host, port, extra)
	if err != nil {
		return err
	}
	s.Nodes = append(s.Nodes, node)
	fmt.Println("校验配置并启动独立节点服务…")
	if err = m.apply(s); err != nil {
		return err
	}
	fmt.Println("\n节点创建完成：" + name)
	fmt.Println(share(node))
	transport := "TCP"
	if protocol == "ss2022" {
		transport = "TCP 和 UDP"
	}
	fmt.Printf("\n请在 VPS 防火墙与云安全组放行 %d 端口的 %s。\n链接也保存在 /etc/sing-box-nodes/links.txt（仅 root 可读）。\n", port, transport)
	return nil
}
func list(m *Manager) error {
	s, err := m.load()
	if err != nil {
		return err
	}
	if len(s.Nodes) == 0 {
		fmt.Println("尚未创建节点。")
		return nil
	}
	for i, n := range s.Nodes {
		fmt.Printf("\n%d. %s · %s · %d\n%s\n", i+1, n.Name, n.Protocol, n.Port, share(n))
	}
	return nil
}
func (c *console) remove(m *Manager) error {
	s, err := m.load()
	if err != nil {
		return err
	}
	if len(s.Nodes) == 0 {
		fmt.Println("尚未创建节点。")
		return nil
	}
	for i, n := range s.Nodes {
		fmt.Printf("%d. %s · %s · %d\n", i+1, n.Name, n.Protocol, n.Port)
	}
	index := 0
	for {
		value, err := c.field("删除哪个节点？输入序号，0 返回，回车取消: ")
		if err != nil {
			return err
		}
		if value == "" {
			return nil
		}
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed < 1 || parsed > len(s.Nodes) {
			fmt.Printf("节点序号无效，请输入 1–%d 的序号。\n", len(s.Nodes))
			continue
		}
		index = parsed
		break
	}
	answer, err := c.ask("确认删除「" + s.Nodes[index-1].Name + "」？输入 y: ")
	if err != nil {
		return err
	}
	if strings.ToLower(answer) != "y" {
		return nil
	}
	next := State{Schema: 1, Nodes: append(append([]Node{}, s.Nodes[:index-1]...), s.Nodes[index:]...)}
	if err = m.apply(next); err != nil {
		return err
	}
	fmt.Println("节点已删除，对应凭据不再有效。")
	return nil
}

// serviceControl 是菜单 8：启动（含开机自启）与停止（含取消
// 自启）分开操作，与重启（菜单 7，不改自启）区分。
func (c *console) serviceControl(m *Manager) error {
	s, err := m.load()
	if err != nil {
		return err
	}
	if len(s.Nodes) == 0 {
		fmt.Println("没有节点，无需启动或停止服务。")
		return nil
	}
	m.printStatus()
	value, err := c.field("1 启动服务（含开机自启） 2 停止服务（含取消自启） 0 返回: ")
	if err != nil {
		return err
	}
	switch value {
	case "1":
		if err = m.startService(s); err != nil {
			return err
		}
		fmt.Println("已启动，并已设置开机自启。")
	case "2":
		if err = m.stopService(); err != nil {
			return err
		}
		fmt.Println("已停止，并已取消开机自启。再次创建/删除节点不会擅自恢复。")
	default:
		fmt.Println("请选择 1 或 2。")
	}
	return nil
}
func (c *console) menu(m *Manager) error {
	for {
		fmt.Println("\nSing-box 节点工具 " + version + " · 核心 " + coreVersion + "\n1. 创建 VLESS Reality\n2. 创建 SS2022\n3. 查看节点链接\n4. 删除节点\n5. 服务状态\n6. 查看日志\n7. 重启节点服务\n8. 启动/停止服务\n9. 卸载\n10. 查询 BBR\n11. 开启 BBR\n0. 退出")
		value, err := c.ask("请选择: ")
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch value {
		case "0":
			return nil
		case "1":
			err = c.create(m, "vless")
		case "2":
			err = c.create(m, "ss2022")
		case "3":
			err = list(m)
		case "4":
			err = c.remove(m)
		case "5":
			m.printStatus()
		case "6":
			var logs string
			logs, err = m.logs()
			fmt.Print(logs)
			if err == nil && !strings.HasSuffix(logs, "\n") {
				fmt.Println()
			}
		case "7":
			s, e := m.load()
			if e != nil {
				err = e
			} else if len(s.Nodes) == 0 {
				fmt.Println("没有节点，无需启动服务。")
			} else {
				activeState, _, stateErr := serviceState(m.run)
				if stateErr != nil {
					err = stateErr
				} else if err = m.apply(s); err == nil {
					// apply 尊重手动停用（inactive 时不重启）；菜单
					// 重启是显式意图，此时再真正重启。原本运行/
					// 失败时 apply 已重启，不重复。
					if activeState == "inactive" {
						err = m.restartService(s)
					}
					if err == nil {
						fmt.Println("已重启。")
					}
				}
			}
		case "8":
			err = c.serviceControl(m)
		case "10":
			err = printBBRStatus()
		case "11":
			err = enableBBRAndReport()
		case "9":
			var removed bool
			removed, err = c.uninstall(realUninstaller())
			if removed {
				return nil
			}
		default:
			fmt.Println("请选择菜单中的序号。")
		}
		if errors.Is(err, errBack) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			fmt.Println("错误：" + err.Error())
		}
	}
}

// stdinIsTerminal 判断标准输入是否为终端；install 后
// 非 tty（脚本化部署）直接退出，不落入交互菜单。
func stdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func run() error {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println("Sing-box Nodes " + version + " / sing-box " + coreVersion)
		return nil
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("请在 Linux VPS 上以 root 运行")
	}
	ignoreDisconnect()
	installInterruptHandler()
	if !validArguments(os.Args[1:]) {
		return errors.New("用法：sb [links|status|version|uninstall]")
	}
	unlock, err := acquireLock("/run/lock/sing-box-nodes.lock")
	if err != nil {
		return err
	}
	defer unlock()
	if len(os.Args) == 3 && os.Args[1] == "install" {
		if err = install(os.Args[2]); err != nil {
			return err
		}
		if !stdinIsTerminal() {
			return nil
		}
	}
	// 卸载不被 .managed 门槛挡：半残安装（标记缺失但残留可识别）
	// 也能进尽力清理；不可识别时 inspect 内部会拒绝。
	if len(os.Args) == 2 && os.Args[1] == "uninstall" {
		_, err := (&console{reader: bufio.NewReader(os.Stdin)}).uninstall(realUninstaller())
		return err
	}
	if _, err = os.Stat(appDir + "/.managed"); err != nil {
		paths := installedPaths()
		if residuals := residualPaths([]string{paths.App, paths.Data, paths.Unit, paths.Launcher}); len(residuals) > 0 {
			return fmt.Errorf("检测到未完成/损坏的安装残留：%s；请运行 nodes uninstall 尽力清理后重新运行 bash install.sh，或直接重新运行 bash install.sh 覆盖修复（节点保留）", strings.Join(residuals, "、"))
		}
		return errors.New("请先解压部署包并运行 bash install.sh")
	}
	m := realManager()
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "links":
			return list(m)
		case "status":
			if !m.printStatus() {
				return errors.New("节点服务未处于正常运行状态")
			}
			return nil
		default:
			return errors.New("用法：sb [links|status|version|uninstall]")
		}
	}
	return (&console{reader: bufio.NewReader(os.Stdin)}).menu(m)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "错误："+err.Error())
		os.Exit(1)
	}
}
