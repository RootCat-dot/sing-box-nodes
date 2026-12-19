package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func sample(t *testing.T, protocol, extra string, port int) Node {
	t.Helper()
	n, err := newNode(protocol, "测试 · "+protocol, "2001:db8::8", port, extra)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
func TestRealityKeysAndURI(t *testing.T) {
	n := sample(t, "vless", defaultSNI, 24443)
	if len(n.PrivateKey) != 43 || len(n.PublicKey) != 43 || n.PrivateKey == n.PublicKey {
		t.Fatal("invalid X25519 pair")
	}
	u, err := url.Parse(share(n))
	if err != nil {
		t.Fatal(err)
	}
	if u.Hostname() != n.Host || u.Port() != "24443" || u.User.Username() != n.UUID || u.Query().Get("flow") != "xtls-rprx-vision" || u.Query().Get("pbk") != n.PublicKey || u.Query().Get("sid") != n.ShortID || u.Fragment != n.Name {
		t.Fatal("Reality URI lost fields")
	}
	if strings.Contains(share(n), n.PrivateKey) {
		t.Fatal("private key leaked to share link")
	}
}
func TestSS2022KeysAndURI(t *testing.T) {
	n := sample(t, "ss2022", "", 25000)
	key, err := base64.StdEncoding.DecodeString(n.Password)
	if err != nil || len(key) != 16 {
		t.Fatal("invalid AES-128 key")
	}
	u, err := url.Parse(share(n))
	if err != nil {
		t.Fatal(err)
	}
	password, ok := u.User.Password()
	if !ok || password != n.Password || u.User.Username() != ssMethod || u.Hostname() != n.Host || u.Fragment != n.Name {
		t.Fatal("SS URI lost fields")
	}
	n.Password = base64.StdEncoding.EncodeToString(make([]byte, 32))
	if validateNode(n) == nil {
		t.Fatal("wrong key length accepted")
	}
}

func TestSS2022CreationNeedsNoCipherSelection(t *testing.T) {
	m := &Manager{dir: t.TempDir(), core: "core-fixture", listen: "127.0.0.1", run: newServiceFixture(t).run}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	c := &console{reader: bufio.NewReader(strings.NewReader("Test SS\n127.0.0.1\ny\n" + strconv.Itoa(port) + "\n"))}
	if err := c.create(m, "ss2022"); err != nil {
		t.Fatal("unexpected extra prompt or create failure", err)
	}
	s, err := m.load()
	if err != nil || len(s.Nodes) != 1 {
		t.Fatal("node not saved", err)
	}
	key, err := base64.StdEncoding.DecodeString(s.Nodes[0].Password)
	if err != nil || len(key) != 16 {
		t.Fatal("wrong SS2022 key")
	}
}
func TestConfigAndValidation(t *testing.T) {
	nodes := []Node{sample(t, "vless", defaultSNI, 24443), sample(t, "ss2022", "", 25000), sample(t, "ss2022", "", 25001)}
	nodes[2].Name = "SS2022 Spare"
	s := State{Schema: 1, Nodes: nodes}
	raw, err := render(s, "::")
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if len(config["inbounds"].([]any)) != 3 || config["experimental"] != nil {
		t.Fatal("unexpected management listener or missing node")
	}
	s.Nodes[2].Port = 25000
	if validateState(s) == nil {
		t.Fatal("duplicate port accepted")
	}
	for _, value := range []string{"bad\nname", "GLOBAL", "comma,name", ""} {
		if validName(value) {
			t.Fatal("bad name accepted")
		}
	}
	for _, value := range []string{"https://example.com", "999.999.999.999", "example.com;id", "-bad.example.com"} {
		if validHost(value) {
			t.Fatal("bad host accepted")
		}
	}
}
func TestExportFixtures(t *testing.T) {
	dir := os.Getenv("NODES_QA_DIR")
	if dir == "" {
		t.Skip("integration fixture not requested")
	}
	ports := map[int]bool{}
	nextPort := func() int {
		for {
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := l.Addr().(*net.TCPAddr).Port
			l.Close()
			if !ports[port] {
				ports[port] = true
				return port
			}
		}
	}
	s := State{Schema: 1}
	for i, item := range []struct{ protocol, extra string }{{"vless", defaultSNI}, {"ss2022", ""}} {
		n := sample(t, item.protocol, item.extra, nextPort())
		n.Host = "127.0.0.1"
		n.Name = fmtName(i)
		s.Nodes = append(s.Nodes, n)
	}
	raw, e := render(s, "127.0.0.1")
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "server.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	raw, e = json.Marshal(s)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "state.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	links := []string{}
	for _, n := range s.Nodes {
		links = append(links, share(n))
	}
	if e = os.WriteFile(filepath.Join(dir, "links.txt"), []byte(strings.Join(links, "\n")), 0600); e != nil {
		t.Fatal(e)
	}
}
func fmtName(index int) string { return []string{"VLESS-Test", "SS2022-Test"}[index] }
