package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"m31labs.dev/canopy/pkg/lsp"
	"m31labs.dev/canopy/pkg/proxy"
	"m31labs.dev/canopy/pkg/socket"
)

var version = "0.20.0"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("canopyls " + version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "daemon" {
		root, enableProxy, err := parseDaemonArgs(os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if err := runDaemon(root, enableProxy); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "client" {
		runClient(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] != "--stdio" {
		cwd, _ := os.Getwd()
		if err := lsp.RunDriver(cwd, os.Args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "canopyls driver: %v\n", err)
			os.Exit(1)
		}
		return
	}
	svc := lsp.NewService(nil)
	srv := lsp.NewServer(os.Stdin, os.Stdout, os.Stderr)
	svc.Register(srv)
	if err := srv.Serve(); err != nil {
		fmt.Fprintf(os.Stderr, "canopyls: %v\n", err)
		os.Exit(1)
	}
}

func parseDaemonArgs(args []string) (string, bool, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", false, err
	}
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	root := fs.String("root", cwd, "workspace root")
	proxyEnabled := fs.Bool("proxy", false, "enable backend proxy")
	if err := fs.Parse(args); err != nil {
		return "", false, err
	}
	if fs.NArg() != 0 {
		return "", false, fmt.Errorf("unexpected daemon arguments: %s", strings.Join(fs.Args(), " "))
	}
	abs, err := filepath.Abs(*root)
	return abs, *proxyEnabled, err
}

func parseClientArgs(args []string) (string, map[string]string, bool, error) {
	autostart := false
	clean := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--autostart" {
			autostart = true
		} else {
			clean = append(clean, arg)
		}
	}
	if len(clean) == 0 {
		return "", nil, autostart, fmt.Errorf("usage: canopyls client [--autostart] <method> [param=value ...]")
	}
	params := make(map[string]string)
	for _, arg := range clean[1:] {
		if i := indexOf(arg, '='); i >= 0 {
			params[arg[:i]] = arg[i+1:]
		} else if _, exists := params["symbol"]; !exists {
			params["symbol"] = arg
		} else {
			params["file"] = arg
		}
	}
	return clean[0], params, autostart, nil
}

func runDaemon(root string, enableProxy bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runDaemonWithContext(root, enableProxy, ctx)
}

func runDaemonWithContext(root string, enableProxy bool, ctx context.Context) error {
	var proxyMgr *proxy.Manager
	if enableProxy {
		proxyMgr = proxy.NewManager(slog.Default())
		proxyMgr.DetectAndSpawn(root)
		defer proxyMgr.Shutdown()
	}
	svc := lsp.NewService(proxyMgr)
	pr, pw := io.Pipe()
	server := lsp.NewServer(pr, io.Discard, os.Stderr)
	svc.Register(server)

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- server.Serve()
	}()

	writeLSP := func(msg string) error {
		_, err := fmt.Fprintf(pw, "Content-Length: %d\r\n\r\n%s", len(msg), msg)
		return err
	}

	initMsg := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootPath":` + mustJSON(root) + `}}`
	initializedMsg := `{"jsonrpc":"2.0","method":"initialized","params":{}}`
	if err := writeLSP(initMsg); err != nil {
		_ = pw.Close()
		return fmt.Errorf("initialize daemon service: %w", err)
	}
	if err := writeLSP(initializedMsg); err != nil {
		_ = pw.Close()
		return fmt.Errorf("initialized notification: %w", err)
	}

	select {
	case err := <-serveErrCh:
		_ = pw.Close()
		if err != nil {
			return fmt.Errorf("daemon server exited: %w", err)
		}
		return nil
	case <-ctx.Done():
		_ = writeLSP(`{"jsonrpc":"2.0","id":2,"method":"shutdown","params":null}`)
		_ = writeLSP(`{"jsonrpc":"2.0","method":"exit","params":null}`)
		_ = pw.Close()
		<-serveErrCh
		return nil
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func runClient(args []string) {
	method, params, autostart, err := parseClientArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cwd, _ := os.Getwd()
	var client *socket.Client
	if autostart {
		client, err = socket.DialOrStart(cwd, func() error {
			exe, e := os.Executable()
			if e != nil {
				return e
			}
			cmd := exec.Command(exe, "daemon", "--root", cwd)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
			return cmd.Start()
		}, 10*time.Second)
	} else {
		client, err = socket.Dial(cwd)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer client.Close()
	var callParams any
	if len(params) > 0 {
		callParams = params
	}
	result, err := client.Call(method, callParams)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	var pretty json.RawMessage
	if json.Unmarshal(result, &pretty) == nil {
		out, _ := json.MarshalIndent(pretty, "", "  ")
		fmt.Println(string(out))
	} else {
		fmt.Println(string(result))
	}
}

func indexOf(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}
