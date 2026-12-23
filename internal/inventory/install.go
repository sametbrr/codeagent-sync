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
// Otherwise the catalog's command is used. A recorded command is never
// passed to a shell.
func InstallCommand(p Program, goos string, sameOS bool) (Command, bool) {
	if form, pkg, ok := recorded(p.Install); ok {
		argv := append(append([]string{}, recordedForms[form].install...), pkg)
		if argv[0] != "brew" || sameOS {
			return Command{Text: strings.Join(argv, " "), Argv: argv, Needs: argv[0]}, true
		}
	}
	return fromRecipe(installText(p.Name, goos), goos)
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
	t, _ := lookup(mine.Name)
	if cmd, ok := fromRecipe(perSystem(t.Upgrade, goos), goos); ok {
		return cmd, true
	}
	if mine.Installer == "script" || mine.Installer == "native" {
		return fromRecipe(perSystem(t.Install, goos), goos) // the script updates too
	}
	return Command{}, false
}

// AppPaths lists where a tool's application may be on this system; tests
// replace it.
var AppPaths = func(name, home string) []string {
	t, _ := lookup(name)
	return appPaths(t, runtime.GOOS, home)
}

var bundleVersion = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>([^<]+)</string>`)

// locateApp finds a tool that is an application, not a command on PATH.
func locateApp(name, home string) Program {
	for _, app := range AppPaths(name, home) {
		if _, err := os.Stat(app); err != nil {
			continue
		}
		p := Program{Name: name, Path: app, Found: true, Installer: "app"}
		// Installed as a Homebrew cask when its install command is one and
		// Homebrew has it.
		if form, cask, ok := recorded(installText(name, runtime.GOOS)); ok && recordedForms[form].install[2] == "--cask" {
			for _, room := range []string{"/opt/homebrew/Caskroom", "/usr/local/Caskroom"} {
				if _, err := os.Stat(filepath.Join(room, cask)); err == nil {
					p.Installer, p.Install = "brew-cask", "brew install --cask "+cask
				}
			}
		}
		if data, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist")); err == nil {
			if m := bundleVersion.FindSubmatch(data); m != nil {
				p.Version = string(m[1])
			}
		}
		return p
	}
	return Program{Name: name}
}
