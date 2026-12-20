// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

const version = "2.1.0"
const coreVersion = "1.14.4"

// coreBinarySHA256 是官方 sing-box 1.14.4 Linux 发行包内 sing-box
// 二进制的 SHA256（发行包本身的摘要见 build.py 的 ASSETS 与
// install.sh）。内核不再随部署包提供，安装时下载；Go 层用此摘要
// 复核已下载内核，直接运行 nodes install 也无法换入其他二进制。
var coreBinarySHA256 = map[string]string{
	"amd64": "1264361b5f8868c8768f7555d3e77e20118bf503c41ac08bb290a0d99056aa3a",
	"arm64": "d953af885f11d6b547c21a3c0ffe70796963afc802fab959d548311002b4908a",
}

const defaultSNI = "www.amd.com"
const defaultPort = 443
const ssMethod = "2022-blake3-aes-128-gcm"

type Node struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	UUID       string `json:"uuid,omitempty"`
	SNI        string `json:"sni,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	PublicKey  string `json:"public_key,omitempty"`
	ShortID    string `json:"short_id,omitempty"`
	Password   string `json:"password,omitempty"`
}
type State struct {
	Schema int    `json:"schema"`
	Nodes  []Node `json:"nodes"`
}

func randomBytes(size int) ([]byte, error) {
	value := make([]byte, size)
	_, err := rand.Read(value)
	return value, err
}
func randomHex(size int) (string, error) {
	value, err := randomBytes(size)
	return hex.EncodeToString(value), err
}
func uuidV4() (string, error) {
	b, err := randomBytes(16)
	if err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

var hostLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 || !strings.Contains(host, ".") || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}
func validName(name string) bool {
	if len([]rune(name)) < 1 || len([]rune(name)) > 128 || strings.TrimSpace(name) != name || strings.ContainsAny(name, ",\r\n\t") {
		return false
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return false
		}
	}
	for _, reserved := range []string{"DIRECT", "REJECT", "REJECT-DROP", "PASS", "GLOBAL", "COMPATIBLE"} {
		if name == reserved {
			return false
		}
	}
	return true
}
func newNode(protocol, name, host string, port int, sni string) (Node, error) {
	n := Node{Name: name, Protocol: protocol, Host: host, Port: port}
	var err error
	n.ID, err = randomHex(8)
	if err != nil {
		return n, err
	}
	switch protocol {
	case "vless":
		n.SNI = sni
		n.UUID, err = uuidV4()
		if err != nil {
			return n, err
		}
		key, e := ecdh.X25519().GenerateKey(rand.Reader)
		if e != nil {
			return n, e
		}
		n.PrivateKey = base64.RawURLEncoding.EncodeToString(key.Bytes())
		n.PublicKey = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
		n.ShortID, err = randomHex(8)
	case "ss2022":
		key, e := randomBytes(16)
		if e != nil {
			return n, e
		}
		n.Password = base64.StdEncoding.EncodeToString(key)
	default:
		return n, errors.New("仅支持 VLESS Reality 和 SS2022")
	}
	if err != nil {
		return n, err
	}
	return n, validateNode(n)
}
func validateNode(n Node) error {
	if !validName(n.Name) || !validHost(n.Host) || n.Port < 1 || n.Port > 65535 {
		return errors.New("节点名称、连接地址或端口无效")
	}
	if len(n.ID) != 16 {
		return errors.New("节点标识无效")
	}
	if _, err := hex.DecodeString(n.ID); err != nil {
		return errors.New("节点标识无效")
	}
	switch n.Protocol {
	case "vless":
		if !validHost(n.SNI) || net.ParseIP(n.SNI) != nil {
			return errors.New("Reality SNI 需要真实域名")
		}
		private, e := base64.RawURLEncoding.DecodeString(n.PrivateKey)
		if e != nil || len(private) != 32 {
			return errors.New("Reality 私钥格式无效")
		}
		key, e := ecdh.X25519().NewPrivateKey(private)
		if e != nil || base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()) != n.PublicKey {
			return errors.New("Reality 密钥不匹配")
		}
		if len(n.ShortID) != 16 {
			return errors.New("Reality Short ID 无效")
		}
		if _, e := hex.DecodeString(n.ShortID); e != nil {
			return errors.New("Reality Short ID 无效")
		}
		if !uuidPattern.MatchString(n.UUID) {
			return errors.New("VLESS UUID 无效")
		}
	case "ss2022":
		key, e := base64.StdEncoding.DecodeString(n.Password)
		if e != nil || len(key) != 16 {
			return errors.New("SS2022 密钥长度无效")
		}
	default:
		return errors.New("节点协议无效")
	}
	return nil
}
func validateState(s State) error {
	if s.Schema != 1 || len(s.Nodes) > 128 {
		return errors.New("状态格式无效或节点数超过 128")
	}
	names, ports, ids := map[string]bool{}, map[int]bool{}, map[string]bool{}
	for _, n := range s.Nodes {
		if err := validateNode(n); err != nil {
			return err
		}
		if names[n.Name] || ports[n.Port] || ids[n.ID] {
			return errors.New("节点名称、端口或标识重复")
		}
		names[n.Name] = true
		ports[n.Port] = true
		ids[n.ID] = true
	}
	return nil
}
func render(s State, listen string) ([]byte, error) {
	if err := validateState(s); err != nil {
		return nil, err
	}
	inbounds := []any{}
	for _, n := range s.Nodes {
		inbound := map[string]any{"tag": "node-" + n.ID, "listen": listen, "listen_port": n.Port}
		if n.Protocol == "vless" {
			inbound["type"] = "vless"
			inbound["users"] = []any{map[string]any{"name": n.ID, "uuid": n.UUID, "flow": "xtls-rprx-vision"}}
			inbound["tls"] = map[string]any{"enabled": true, "server_name": n.SNI, "reality": map[string]any{"enabled": true, "handshake": map[string]any{"server": n.SNI, "server_port": 443}, "private_key": n.PrivateKey, "short_id": []string{n.ShortID}}}
		} else {
			inbound["type"] = "shadowsocks"
			inbound["method"] = ssMethod
			inbound["password"] = n.Password
		}
		inbounds = append(inbounds, inbound)
	}
	config := map[string]any{"log": map[string]any{"level": "warn", "timestamp": true}, "dns": map[string]any{"servers": []any{map[string]any{"type": "local", "tag": "local"}}}, "inbounds": inbounds, "outbounds": []any{map[string]any{"type": "direct", "tag": "direct"}}, "route": map[string]any{"final": "direct", "default_domain_resolver": "local"}}
	return json.MarshalIndent(config, "", "  ")
}
func share(n Node) string {
	host := net.JoinHostPort(n.Host, fmt.Sprint(n.Port))
	name := url.PathEscape(n.Name)
	if n.Protocol == "ss2022" {
		return "ss://" + ssMethod + ":" + url.QueryEscape(n.Password) + "@" + host + "#" + name
	}
	query := url.Values{"encryption": {"none"}, "security": {"reality"}, "type": {"tcp"}, "flow": {"xtls-rprx-vision"}, "sni": {n.SNI}, "fp": {"chrome"}, "pbk": {n.PublicKey}, "sid": {n.ShortID}}
	return "vless://" + n.UUID + "@" + host + "?" + query.Encode() + "#" + name
}
