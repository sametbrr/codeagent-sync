package inventory

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Command installs a program.
type Command struct {
	Text  string   `json:"command"`         // as the user would type it
	Argv  []string `json:"-"`               // what is run
	Needs string   `json:"needs,omitempty"` // the program that has to be on PATH first
}

// recipes are the install commands of the programs codeagent-sync knows,
// per system ("" fits every system). They win over what another machine
// recorded: that machine may have installed the program another way.
var recipes = map[string]map[string]string{
	"claude": {
		"":        "curl -fsSL https://claude.ai/install.sh | bash",
		"windows": "irm https://claude.ai/install.ps1 | iex",
	},
	"codex":          {"": "npm install -g @openai/codex"},
	"codeagent-sync": {"": "npm install -g codeagent-sync"},
	"codeagent-kit": {
		"":        "curl -fsSL https://raw.githubusercontent.com/sametbrr/codeagent-kit/main/install.sh | sh",
		"windows": "irm https://raw.githubusercontent.com/sametbrr/codeagent-kit/main/install.ps1 | iex",
	},
	"antigravity": {"darwin": "brew install --cask antigravity"},
}

// manual is where to get a program that no command installs on a system.
var manual = map[string]string{
	"antigravity": "https://antigravity.google/download",
}

// Manual returns the page a program is downloaded from, when it is known.
func Manual(name string) string { return manual[name] }

// Known reports whether codeagent-sync has its own install command or
// download page for a program.
func Known(name string) bool {
	_, r := recipes[name]
	_, m := manual[name]
	return r || m
}

var (
	packageName = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	// recordedForms are the commands a machine file may ask to run: a known
	// installer followed by one package name. Anything else is shown, not run.
	recordedForms = [][]string{
		{"npm", "install", "-g"},
		{"brew", "install", "--cask"},
		{"brew", "install"},
		{"pipx", "install"},
		{"uv", "tool", "install"},
		{"python3", "-m", "pip", "install", "--user"},
	}
)

// InstallCommand returns the command that installs a program on a system:
// codeagent-sync's own recipe when it has one, otherwise the command another
// machine recorded, when it is a plain package install. A recorded command
// is never passed to a shell.
func InstallCommand(p Program, goos string) (Command, bool) {
	if r, ok := recipes[p.Name]; ok {
		text, ok := r[goos]
		if !ok {
			text, ok = r[""]
		}
		if !ok {
			return Command{}, false
		}
		fields := strings.Fields(text)
		if !strings.Contains(text, "|") {
			return Command{Text: text, Argv: fields, Needs: fields[0]}, true
		}
		if goos == "windows" {
			return Command{Text: text, Argv: []string{"powershell", "-NoProfile", "-Command", text}, Needs: "powershell"}, true
		}
		return Command{Text: text, Argv: []string{"sh", "-c", text}, Needs: fields[0]}, true
	}
	fields := strings.Fields(p.Install)
	for _, form := range recordedForms {
		if len(fields) != len(form)+1 || !packageName.MatchString(fields[len(form)]) {
			continue
		}
		match := true
		for i, word := range form {
			match = match && fields[i] == word
		}
		if match {
			return Command{Text: strings.Join(fields, " "), Argv: fields, Needs: fields[0]}, true
		}
	}
	return Command{}, false
}

// AppPaths lists where the application of Antigravity may be; tests replace it.
var AppPaths = func(home string) []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Applications/Antigravity.app", filepath.Join(home, "Applications", "Antigravity.app")}
	case "windows":
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return []string{filepath.Join(local, "Programs", "Antigravity", "Antigravity.exe")}
		}
		return nil
	}
	return []string{"/usr/share/antigravity", "/opt/Antigravity"}
}

var bundleVersion = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>([^<]+)</string>`)

// locateAntigravity finds Antigravity, which is an application more often
// than a program on PATH.
func locateAntigravity(home string) Program {
	for _, name := range []string{"antigravity", "agy"} {
		if p := locate(name); p.Found {
			p.Name = "antigravity"
			return p
		}
	}
	for _, app := range AppPaths(home) {
		if _, err := os.Stat(app); err != nil {
			continue
		}
		p := Program{Name: "antigravity", Path: app, Found: true, Installer: "app"}
		if data, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist")); err == nil {
			if m := bundleVersion.FindSubmatch(data); m != nil {
				p.Version = string(m[1])
			}
		}
		return p
	}
	return Program{Name: "antigravity"}
}
