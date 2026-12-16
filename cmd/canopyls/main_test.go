package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/socket"
)

func TestParseDaemonArgs(t *testing.T) {
	dir := t.TempDir()
	root, enabled, err := parseDaemonArgs([]string{"--root", dir, "--proxy"})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(dir)
	if root != want || !enabled {
		t.Fatalf("got root=%q proxy=%v", root, enabled)
	}
}

func TestParseClientArgs(t *testing.T) {
	method, params, auto, err := parseClientArgs([]string{"--autostart", "refs", "Thing", "file=x.go"})
	if err != nil {
		t.Fatal(err)
	}
	if method != "refs" || !auto || params["symbol"] != "Thing" || params["file"] != "x.go" {
		t.Fatalf("unexpected parse: %q %#v %v", method, params, auto)
	}
}

func TestDaemonClientRoundTrip(t *testing.T) {
	root := t.TempDir()
	srv := socket.NewServer(root, nil)
	srv.Handle("ping", func(json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	client, err := socket.DialWithRetry(root, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var got map[string]bool
	result, err := client.Call("ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatal(err)
	}
	if !got["ok"] {
		t.Fatalf("unexpected ping result: %s", result)
	}
}

func TestParseDaemonArgsDefaultsToCWD(t *testing.T) {
	root, enabled, err := parseDaemonArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	if root != cwd || enabled {
		t.Fatalf("got root=%q proxy=%v, want cwd=%q false", root, enabled, cwd)
	}
}
