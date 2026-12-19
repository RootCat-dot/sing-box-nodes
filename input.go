package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

var errBack = errors.New("返回菜单")

func (c *console) field(label string) (string, error) {
	value, err := c.ask(label)
	if err == nil && value == "0" {
		return "", errBack
	}
	return value, err
}

// sensitivePorts 是占用后可能锁机或影响系统服务的端口，创建
// 节点选用时警告确认（443 等常用节点端口不在内）。
var sensitivePorts = map[int]string{
	21: "FTP", 22: "SSH", 23: "Telnet", 25: "SMTP", 53: "DNS",
	110: "POP3", 143: "IMAP", 993: "IMAPS", 995: "POP3S",
	3306: "MySQL", 3389: "远程桌面", 5432: "PostgreSQL",
	5900: "VNC", 6379: "Redis", 27017: "MongoDB",
}

func (c *console) port(s State, udp bool, available func(int, bool) bool) (int, error) {
	for {
		value, err := c.field(fmt.Sprintf("监听端口 [%d]: ", defaultPort))
		if err != nil {
			return 0, err
		}
		if value == "" {
			value = strconv.Itoa(defaultPort)
		}
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			fmt.Println("请输入 1–65535 的端口。")
			continue
		}
		used := false
		for _, node := range s.Nodes {
			if node.Port == port {
				used = true
				break
			}
		}
		if used {
			fmt.Printf("%d 已被现有节点使用，请输入其他端口。\n", port)
			continue
		}
		if service, sensitive := sensitivePorts[port]; sensitive {
			fmt.Printf("警告：%d 是 %s 的常用端口，节点占用后该服务将无法使用此端口", port, service)
			if port == 22 {
				fmt.Print("，若 SSH 正使用 22 端口可能导致无法远程登录（锁机）")
			}
			fmt.Println("。")
			answer, err := c.field("确认仍使用此端口？输入 y 确认，回车重填，0 返回: ")
			if err != nil {
				return 0, err
			}
			if !strings.EqualFold(answer, "y") {
				continue
			}
		}
		if !available(port, udp) {
			fmt.Printf("%d 已被占用或无法绑定，请输入其他端口。\n", port)
			continue
		}
		return port, nil
	}
}

func checkRealitySNI(host string) error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(host, "443"), &tls.Config{ServerName: host, MinVersion: tls.VersionTLS13})
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

func (c *console) sni(check func(string) error) (string, error) {
	for {
		value, err := c.field("Reality SNI [" + defaultSNI + "]: ")
		if err != nil {
			return "", err
		}
		if value == "" {
			value = defaultSNI
		}
		if !validHost(value) || net.ParseIP(value) != nil {
			fmt.Println("SNI 需要真实域名，不要填写网址或 IP。")
			continue
		}
		fmt.Println("检查 SNI 的 TLS 1.3 握手可达性…")
		if check(value) == nil {
			return value, nil
		}
		fmt.Println("SNI 检测未通过。")
		answer, err := c.field("回车重填，y 仍使用此 SNI，0 返回: ")
		if err != nil {
			return "", err
		}
		if strings.EqualFold(answer, "y") {
			return value, nil
		}
	}
}
