package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sametbrr/codeagent-sync/internal/platform"
)

func TestCatalogFlow(t *testing.T) {
	m := newCLIMachine(t)
	m.write(".claude.json", `{"mcpServers":{"demo":{"type":"http","url":"https://example.test/mcp","headers":{"X-Key":"private"}}}}`)
	m.write(".gemini/config/mcp_config.json", `{"other":123}`)
	m.write(".grok/config.toml", "model = 'local'\n")
	m.mustRun("share", "mcp:demo", "--from", "claude", "--to", "hub", "-y")
	for _, agent := range []string{"grok", "antigravity", "codex"} {
		m.mustRun("share", "mcp:demo", "--from", "hub", "--to", agent, "-y")
		if code, _, _ := m.run("share", "mcp:demo", "--from", "hub", "--to", agent, "-y"); code == 0 {
			t.Fatal("overwrote existing server")
		}
	}
	got := m.mustRun("scan", "--all", "--json")
	if strings.Contains(got, "private") || !strings.Contains(got, `["antigravity","claude","codex","grok","hub"]`) {
		t.Fatal(got)
	}
	if !strings.Contains(m.read(".grok/config.toml"), "model = 'local'") || !strings.Contains(m.read(".gemini/config/mcp_config.json"), "serverUrl") {
		t.Fatal("wrong translation")
	}
	m.mustRun("gateway", "remove", "demo")
	if strings.Contains(m.read(".codeagent-sync/gateway.local.json"), "private") {
		t.Fatal("server still configured")
	}
	if runtime.GOOS == "windows" {
		return
	}
	m.write(".agents/skills/example/SKILL.md", "hello")
	m.write(".agents/plugins/demo/plugin.json", `{"name":"demo"}`)
	for _, id := range []string{"skill:example", "plugin:demo"} {
		m.mustRun("share", id, "--from", "hub", "--to", "grok", "-y")
	}
	if m.read(".grok/skills/example/SKILL.md") != "hello" {
		t.Fatal("skill missing")
	}
	m.mustRun("undo", "--yes")
	if _, e := os.Lstat(filepath.Join(m.home, ".grok/plugins/demo")); !os.IsNotExist(e) {
		t.Fatalf("undo: %v", e)
	}
}

func TestGatewayLazy(t *testing.T) {
	ctx := t.Context()
	id := &mcp.Implementation{Name: "fixture", Version: "1"}
	var starts atomic.Int32
	upstream := mcp.NewServer(id, nil)
	mcp.AddTool(upstream, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in map[string]any) (*mcp.CallToolResult, any, error) {
		return nil, in, nil
	})
	h := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { starts.Add(1); return upstream }, nil))
	defer h.Close()
	s := gateway(func() (servers, error) { return servers{"fixture": {"url": h.URL}}, nil })
	a, b := mcp.NewInMemoryTransports()
	ss, e := s.Connect(ctx, a, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer ss.Close()
	cs, e := mcp.NewClient(id, nil).Connect(ctx, b, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	call := func(name string, data any) string {
		r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: data})
		if e != nil || r.IsError {
			t.Fatalf("%v %+v", e, r)
		}
		buf, _ := json.Marshal(r)
		return string(buf)
	}
	if !strings.Contains(call("servers", map[string]any{}), "fixture") || starts.Load() != 0 {
		t.Fatal("eager start")
	}
	if !strings.Contains(call("dispatch", query{Server: "fixture"}), "echo") {
		t.Fatal("missing tool")
	}
	if !strings.Contains(call("dispatch", query{Server: "fixture", Tool: "echo", Arguments: map[string]any{"text": "hello"}}), "hello") {
		t.Fatal("bad result")
	}
}

func TestExtraAgentAuto(t *testing.T) {
	oldTrust := codexTrust
	codexTrust = func(context.Context, string) (map[string]string, error) { return nil, nil }
	t.Cleanup(func() { codexTrust = oldTrust })
	executable = func() (string, error) { return filepath.Join(os.Getenv("HOME"), ".local/bin/codeagent-sync"), nil }
	t.Cleanup(func() { executable = os.Executable })
	m, _ := newSyncedPair(t)
	m.write(".grok/config.toml", "")
	m.write(".gemini/config/hooks.json", `{"custom":{"Stop":[]}}`)
	m.mustRun("auto", "enable")
	m.mustRun("auto", "enable")
	for _, path := range []string{".grok/hooks/codeagent-sync.json", ".gemini/config/hooks.json"} {
		if strings.Count(m.read(path), "hook sync") != 2 {
			t.Fatal(m.read(path))
		}
	}
	m.mustRun("auto", "disable")
	if b := m.read(".gemini/config/hooks.json"); !strings.Contains(b, "custom") || strings.Contains(b, "hook sync") {
		t.Fatal(b)
	}
}

func TestCatalogSync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory links")
	}
	a, b := newSyncedPair(t)
	for _, m := range []*cliMachine{a, b} {
		m.write(".gemini/config/mcp_config.json", "{}")
		m.write(".grok/config.toml", "")
	}
	a.write(".agents/plugins/example/plugin.json", `{"name":"example"}`)
	a.write(".agents/plugins/example/.env", "secret")
	a.write(".agents/skills/plain/SKILL.md", "hello")
	a.write(".codeagent-sync/gateway.local.json", `{"mcpServers":{"private":{"command":"demo"}}}`)
	for _, id := range []string{"plugin:example", "skill:plain", "mcp:codeagent-gateway"} {
		for range 2 {
			a.mustRun("share", id, "--from", "hub", "--to", "all", "-y")
		}
	}
	a.mustRun("sync")
	b.mustRun("sync")
	for _, path := range []string{".grok/plugins/example/plugin.json", ".gemini/config/plugins/example/plugin.json", ".grok/skills/plain/SKILL.md"} {
		if b.read(path) != a.read(path) {
			t.Fatal(path)
		}
	}
	for _, path := range []string{".agents/plugins/example/.env", ".codeagent-sync/gateway.local.json"} {
		if _, err := os.Stat(filepath.Join(b.home, path)); !os.IsNotExist(err) {
			t.Fatal(path)
		}
	}
}

func TestGatewayInventory(t *testing.T) {
	m := newCLIMachine(t)
	d := platform.ResolveDirs(m.home, func(string) string { return "" })
	exe := "codeagent-sync"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	m.write(exe, "fixture")
	path := filepath.Join(m.home, exe)
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", m.home)
	m.write(".codeagent-sync/gateway.local.json", `{"mcpServers":{"demo":{"command":"`+exe+`"},"missing":{"command":"no-such-command"},"remote":{"url":"https://example.test"}}}`)
	if len(gatewayPrograms(d)) != 0 {
		t.Fatal("unconnected gateway")
	}
	m.write(".codex/config.toml", "[mcp_servers.codeagent-gateway]\ncommand='codeagent-sync'\nargs=['gateway']\n")
	got := gatewayPrograms(d)
	if len(got) != 2 || !got[0].Found || got[1].Found || got[0].For[0] != "gateway:demo" {
		t.Fatalf("%+v", got)
	}
}
