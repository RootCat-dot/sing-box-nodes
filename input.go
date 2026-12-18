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
