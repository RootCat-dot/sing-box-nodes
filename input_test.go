package main

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testConsole(input string) *console {
	return &console{reader: bufio.NewReader(strings.NewReader(input))}
}

func TestPortDefaultsTo443AndChecksManualInput(t *testing.T) {
	for _, udp := range []bool{false, true} {
		seen := []int{}
		port, err := testConsole("\n").port(State{}, udp, func(port int, checkUDP bool) bool {
			if checkUDP != udp {
				t.Fatal("wrong transport check")
			}
			seen = append(seen, port)
			return true
		})
		if err != nil || port != 443 || !reflect.DeepEqual(seen, []int{443}) {
			t.Fatal(port, seen, err)
		}
	}
	seen := []int{}
	port, err := testConsole("\nnot-a-port\n65536\n8443\n").port(State{}, true, func(port int, udp bool) bool { seen = append(seen, port); return port == 8443 })
	if err != nil || port != 8443 || !reflect.DeepEqual(seen, []int{443, 8443}) {
		t.Fatal("occupied default silently changed", port, seen, err)
	}
}
func TestExistingNodePortMustBeChanged(t *testing.T) {
	state := State{Nodes: []Node{{Port: 443}}}
	port, err := testConsole("\n8443\n").port(state, false, func(port int, _ bool) bool {
		if port == 443 {
			t.Fatal("existing node port probed")
		}
		return true
	})
	if err != nil || port != 8443 {
		t.Fatal(port, err)
	}
}
func TestSNIReentersWithoutRepeatingNodeFields(t *testing.T) {
	seen := []string{}
	got, err := testConsole("https://bad.example\nbad.example\n\n\n").sni(func(sni string) error {
		seen = append(seen, sni)
		if sni == "bad.example" {
			return errors.New("unreachable")
		}
		return nil
	})
	if err != nil || got != defaultSNI || !reflect.DeepEqual(seen, []string{"bad.example", defaultSNI}) {
		t.Fatal(got, seen, err)
	}
	got, err = testConsole("unreachable.example\ny\n").sni(func(string) error { return errors.New("unreachable") })
	if err != nil || got != "unreachable.example" {
		t.Fatal("explicit override lost", got, err)
	}
}
func TestInputsCanReturnWithoutChangingNodes(t *testing.T) {
	for _, input := range []string{"0\n", "Test\n0\n", "Test\n127.0.0.1\n0\n"} {
		m := &Manager{dir: t.TempDir(), run: func(string, ...string) ([]byte, error) { t.Fatal("service touched after cancel"); return nil, nil }}
		if err := testConsole(input).create(m, "ss2022"); !errors.Is(err, errBack) {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(m.dir, "state.json")); !os.IsNotExist(err) {
			t.Fatal("state changed after cancellation")
		}
	}
	if _, err := testConsole("0\n").sni(func(string) error { t.Fatal("network checked after cancel"); return nil }); !errors.Is(err, errBack) {
		t.Fatal(err)
	}
	if _, err := testConsole("\n0\n").sni(func(string) error { return errors.New("unreachable") }); !errors.Is(err, errBack) {
		t.Fatal(err)
	}
	if _, err := testConsole("").port(State{}, false, func(int, bool) bool { return true }); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
