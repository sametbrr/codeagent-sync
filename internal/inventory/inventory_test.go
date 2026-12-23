package inventory

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstaller(t *testing.T) {
	for real, want := range map[string]string{
		"/opt/homebrew/lib/node_modules/@openai/codex/bin/codex.js": "npm install -g @openai/codex",
		"/usr/local/lib/node_modules/uisight/src/cli.mjs":           "npm install -g uisight",
		"/opt/homebrew/Cellar/uv/0.12.9/bin/uvx":                    "brew install uv",
		"/opt/homebrew/Caskroom/codex/0.157.0/codex":                "brew install --cask codex",
		"/home/u/.local/pipx/venvs/markitdown-mcp/bin/markitdown":   "pipx install markitdown-mcp",
		"/home/u/.local/share/uv/tools/serena/bin/serena":           "uv tool install serena",
	} {
		if _, got := installer("x", real); got != want {
			t.Errorf("%s: %q, want %q", real, got, want)
		}
	}
	if kind, cmd := installer("claude", "/Users/u/.local/share/claude/versions/2.1.282"); kind != "native" || !strings.Contains(cmd, "claude.ai/install") {
		t.Errorf("claude native: %s %s", kind, cmd)
	}
	if kind, _ := installer("node_repl", "/Applications/ChatGPT.app/Contents/Resources/cua_node/bin/node_repl"); kind != "app" {
		t.Errorf("app: %s", kind)
	}
}

func TestCompare(t *testing.T) {
	old := onPath
	onPath = func(name string) bool { return name == "elsewhere" }
	t.Cleanup(func() { onPath = old })
	here := Machine{Name: "b", OS: runtime.GOOS, Tools: []Program{{Name: "claude", Version: "2.1.0", Found: true}, {Name: "codex"}}}
	other := Machine{Name: "a", OS: runtime.GOOS,
		Tools:    []Program{{Name: "claude", Version: "2.1.282", Found: true}, {Name: "codex", Version: "0.157.0", Found: true, Install: "npm install -g @openai/codex"}},
		Programs: []Program{{Name: "codegraph", Found: true, Install: "npm install -g @colbymchenry/codegraph"}, {Name: "gone"}, {Name: "elsewhere", Found: true}}}
	got := Compare(here, []Machine{here, other})
	names := map[string]Missing{}
	for _, m := range got {
		names[m.Name] = m
	}
	if len(got) != 3 || names["claude"].Here != "2.1.0" || names["codex"].Install == "" || !names["codegraph"].SameKind {
		t.Errorf("Compare = %+v", got)
	}
}

func TestInstallCommand(t *testing.T) {
	for _, c := range []struct {
		p    Program
		goos string
		want string // the first words of what is run; "" when nothing is
	}{
		{Program{Name: "codeagent-kit"}, "darwin", "sh -c curl"},
		{Program{Name: "codeagent-kit"}, "windows", "powershell -NoProfile -Command irm"},
		{Program{Name: "antigravity"}, "darwin", "brew install --cask antigravity"},
		{Program{Name: "antigravity"}, "linux", ""},
		// A recipe wins over what the other machine recorded.
		{Program{Name: "codex", Install: "brew install --cask codex"}, "linux", "npm install -g @openai/codex"},
		{Program{Name: "dokploy-mcp", Install: "npm install -g @dokploy/mcp"}, "linux", "npm install -g @dokploy/mcp"},
		{Program{Name: "uvx", Install: "brew install uv"}, "darwin", "brew install uv"},
		{Program{Name: "m", Install: "python3 -m pip install --user markitdown-mcp"}, "linux", "python3 -m pip install --user markitdown-mcp"},
		// Recorded commands that are not a plain package install are not run.
		{Program{Name: "x", Install: "npm install -g x; rm -rf ~"}, "linux", ""},
		{Program{Name: "x", Install: "npm install -g --prefix=/tmp"}, "linux", ""},
		{Program{Name: "x", Install: "npm install -g $(id)"}, "linux", ""},
		{Program{Name: "x", Install: "curl https://example.test/install.sh | sh"}, "linux", ""},
		{Program{Name: "x"}, "linux", ""},
	} {
		cmd, ok := InstallCommand(c.p, c.goos)
		got := strings.Join(cmd.Argv, " ")
		if ok != (c.want != "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s on %s (%q): %q, %v; want %q", c.p.Name, c.goos, c.p.Install, got, ok, c.want)
		}
	}
	if Manual("antigravity") == "" || !Known("antigravity") || Known("dokploy-mcp") {
		t.Error("what is known")
	}
}

func TestLocateAntigravity(t *testing.T) {
	old := AppPaths
	t.Cleanup(func() { AppPaths = old })
	t.Setenv("PATH", t.TempDir())
	app := filepath.Join(t.TempDir(), "Antigravity.app")
	AppPaths = func(string) []string { return []string{app} }
	if p := locateAntigravity(""); p.Found {
		t.Errorf("found without the application: %+v", p)
	}
	if err := os.MkdirAll(filepath.Join(app, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	plist := "<dict><key>CFBundleShortVersionString</key>\n\t<string>2.41.1</string></dict>"
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := locateAntigravity(""); !p.Found || p.Version != "2.41.1" || p.Installer != "app" {
		t.Errorf("the application: %+v", p)
	}
}
