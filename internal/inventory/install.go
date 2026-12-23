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

// recipes are the install commands of the providers and CodeAgent tools,
// per system ("" fits every system). They are used when the other machine
// did not record a package install this machine can repeat.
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
	"codeagent-router": {
		"":        "curl -fsSL https://raw.githubusercontent.com/sametbrr/codeagent-router/main/install.sh | sh",
		"windows": "irm https://raw.githubusercontent.com/sametbrr/codeagent-router/main/install.ps1 | iex",
	},
	"antigravity": {"darwin": "brew install --cask antigravity"},
	"agy":         {"darwin": "brew install --cask antigravity-cli"},
}

// upgrades bring a program to its latest version where that is not the
// install command run again.
var upgrades = map[string]map[string]string{
	"claude":         {"": "claude update"},
	"codeagent-sync": {"": "codeagent-sync update"},
}

// manual is where to get a program that no command installs on a system.
var manual = map[string]string{
	"antigravity": "https://antigravity.google/download",
	"agy":         "https://antigravity.google/product/antigravity-cli",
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

func recipeText(table map[string]map[string]string, name, goos string) string {
	if text, ok := table[name][goos]; ok {
		return text
	}
	return table[name][""]
}

// fromRecipe turns a recipe into a command; one with a pipe needs a shell.
func fromRecipe(text, goos string) (Command, bool) {
	if text == "" {
		return Command{}, false
	}
	fields := strings.Fields(text)
	switch {
	case !strings.Contains(text, "|"):
		return Command{Text: text, Argv: fields, Needs: fields[0]}, true
	case goos == "windows":
		return Command{Text: text, Argv: []string{"powershell", "-NoProfile", "-Command", text}, Needs: "powershell"}, true
	}
	return Command{Text: text, Argv: []string{"sh", "-c", text}, Needs: fields[0]}, true
}

var (
	packageName = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	versionText = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]*$`)
	// recordedForms are the commands a machine file may ask to run: a known
	// installer followed by one package name, and what upgrades that
	// package. Anything else is shown, not run.
	recordedForms = []struct{ install, upgrade []string }{
		{[]string{"npm", "install", "-g"}, []string{"npm", "install", "-g"}},
		{[]string{"brew", "install", "--cask"}, []string{"brew", "upgrade", "--cask"}},
		{[]string{"brew", "install"}, []string{"brew", "upgrade"}},
		{[]string{"pipx", "install"}, []string{"pipx", "upgrade"}},
		{[]string{"uv", "tool", "install"}, []string{"uv", "tool", "upgrade"}},
		{[]string{"python3", "-m", "pip", "install", "--user"}, []string{"python3", "-m", "pip", "install", "--user", "--upgrade"}},
	}
)

// recorded parses a recorded install command: the form it has and the
// package it names.
func recorded(install string) (form int, pkg string, ok bool) {
	fields := strings.Fields(install)
	for i, f := range recordedForms {
		if len(fields) != len(f.install)+1 || !packageName.MatchString(fields[len(f.install)]) {
			continue
		}
		match := true
		for j, word := range f.install {
			match = match && fields[j] == word
		}
		if match {
			return i, fields[len(f.install)], true
		}
	}
	return 0, "", false
}

// InstallCommand returns the command that installs a program on a system.
// The way the other machine installed it comes first, so that every machine
// is set up the same way: its recorded command is used when it is a plain
// package install (Homebrew only when that machine runs the same system).
// Otherwise codeagent-sync's own recipe is used. A recorded command is
// never passed to a shell.
func InstallCommand(p Program, goos string, sameOS bool) (Command, bool) {
	if form, pkg, ok := recorded(p.Install); ok {
		argv := append(append([]string{}, recordedForms[form].install...), pkg)
		if argv[0] != "brew" || sameOS {
			return Command{Text: strings.Join(argv, " "), Argv: argv, Needs: argv[0]}, true
		}
	}
	return fromRecipe(recipeText(recipes, p.Name, goos), goos)
}

// UpgradeCommand returns the command that brings this machine's program to
// the version another machine has, through the installer it was installed
// with here. npm installs that exact version; the others their latest.
func UpgradeCommand(mine Program, want, goos string) (Command, bool) {
	if form, pkg, ok := recorded(mine.Install); ok {
		argv := append([]string{}, recordedForms[form].upgrade...)
		if argv[0] == "npm" && versionText.MatchString(want) {
			pkg += "@" + want
		}
		argv = append(argv, pkg)
		return Command{Text: strings.Join(argv, " "), Argv: argv, Needs: argv[0]}, true
	}
	if cmd, ok := fromRecipe(recipeText(upgrades, mine.Name, goos), goos); ok {
		return cmd, true
	}
	if mine.Installer == "script" || mine.Installer == "native" {
		return fromRecipe(recipeText(recipes, mine.Name, goos), goos) // the script updates too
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

// locateAntigravity finds the Antigravity application; its command line,
// agy, is installed and recorded by itself.
func locateAntigravity(home string) Program {
	for _, app := range AppPaths(home) {
		if _, err := os.Stat(app); err != nil {
			continue
		}
		p := Program{Name: "antigravity", Path: app, Found: true, Installer: "app"}
		for _, room := range []string{"/opt/homebrew/Caskroom/antigravity", "/usr/local/Caskroom/antigravity"} {
			if _, err := os.Stat(room); err == nil {
				p.Installer, p.Install = "brew-cask", "brew install --cask antigravity"
			}
		}
		if data, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist")); err == nil {
			if m := bundleVersion.FindSubmatch(data); m != nil {
				p.Version = string(m[1])
			}
		}
		return p
	}
	return Program{Name: "antigravity"}
}
