// Package inventory records how the agent tools are installed on a machine
// — their versions, how they were installed, the programs their MCP servers
// start — so that another machine can be set up the same way. Every machine
// writes its own file, machines/<name>.yaml in the state directory, which
// syncs; nothing secret goes in it.
package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"github.com/sametbrr/codeagent-sync/internal/platform"
	"github.com/sametbrr/codeagent-sync/internal/projects"
	"github.com/sametbrr/codeagent-sync/internal/util"
)

// Dir is the directory of the machine files, inside the state directory.
const Dir = "machines"

// Schema is the version of the machine file: 2 added the providers and
// CodeAgent tools that no MCP server starts, and the versions of programs.
const Schema = 2

// Machine is what one machine has.
type Machine struct {
	Name          string    `yaml:"machine" json:"machine"`
	Schema        int       `yaml:"schema,omitempty" json:"schema,omitempty"`
	OS            string    `yaml:"os" json:"os"`
	Arch          string    `yaml:"arch" json:"arch"`
	Updated       time.Time `yaml:"updated" json:"updated"`
	CodeagentSync string    `yaml:"codeagent_sync,omitempty" json:"codeagent_sync,omitempty"`
	Tools         []Program `yaml:"tools" json:"tools"`
	Programs      []Program `yaml:"programs,omitempty" json:"programs,omitempty"`
}

// Program is an installed program: an agent tool, or a program an MCP
// server starts.
type Program struct {
	Name      string   `yaml:"name" json:"name"`
	Version   string   `yaml:"version,omitempty" json:"version,omitempty"`
	Path      string   `yaml:"path,omitempty" json:"path,omitempty"`
	Found     bool     `yaml:"found" json:"found"`
	Installer string   `yaml:"installer,omitempty" json:"installer,omitempty"` // native, npm, brew, brew-cask, pipx, uv, app
	Install   string   `yaml:"install,omitempty" json:"install,omitempty"`     // the command that installs it
	For       []string `yaml:"for,omitempty" json:"for,omitempty"`             // the MCP servers, skills and plugins that use it
	Runs      []string `yaml:"runs,omitempty" json:"runs,omitempty"`           // the packages a runner (npx, uvx) starts
}

const semver = `(\d+\.\d+\.\d+)`

// Collect describes this machine.
func Collect(ctx context.Context, d platform.Dirs, name, version string) Machine {
	m := Machine{Name: name, Schema: Schema, OS: runtime.GOOS, Arch: runtime.GOARCH, Updated: time.Now().UTC(), CodeagentSync: version}
	at := map[string]int{}
	for _, t := range catalog {
		at[t.Name] = len(m.Tools)
		m.Tools = append(m.Tools, Find(ctx, t.Name, d.Home))
	}
	for _, p := range usedPrograms(d) {
		if i, ok := at[p.Name]; ok {
			m.Tools[i].For = p.For
			continue
		}
		m.Programs = append(m.Programs, p)
	}
	return m
}

// Find tells whether and how a tool is installed here, and its version:
// by its commands on PATH, or as an application when the catalog says
// where that is.
func Find(ctx context.Context, name, home string) Program {
	t, _ := lookup(name)
	commands := t.Commands
	if len(commands) == 0 && len(t.Apps) == 0 {
		commands = []string{name}
	}
	for _, c := range commands {
		p := locate(c)
		if !p.Found {
			continue
		}
		p.Name = name
		if p.Installer == "" {
			p.Installer, p.Install = installer(name, "")
		}
		if v := runVersion(ctx, p.Path, semver); v != "" {
			p.Version = v
		}
		return p
	}
	if len(t.Apps) > 0 {
		return locateApp(name, home)
	}
	return Program{Name: name}
}

// locate finds a program by name or path and tells how it was installed.
func locate(nameOrPath string) Program {
	p := Program{Name: filepath.Base(nameOrPath)}
	path := nameOrPath
	if !filepath.IsAbs(path) {
		found, err := exec.LookPath(nameOrPath)
		if err != nil {
			return p
		}
		path = found
	} else if _, err := os.Stat(path); err != nil {
		p.Path = path
		return p
	}
	p.Path, p.Found = path, true
	real := path
	if r, err := filepath.EvalSymlinks(path); err == nil {
		real = r
	}
	p.Installer, p.Install = installer(p.Name, filepath.ToSlash(real))
	p.Version = pathVersion(filepath.ToSlash(real))
	return p
}

var (
	nodeModules = regexp.MustCompile(`/node_modules/((?:@[^/]+/)?[^/]+)/`)
	brewCellar  = regexp.MustCompile(`/Cellar/([^/]+)/`)
	brewCask    = regexp.MustCompile(`/Caskroom/([^/]+)/`)
	pipxVenv    = regexp.MustCompile(`/pipx/venvs/([^/]+)/`)
	uvTool      = regexp.MustCompile(`/uv/tools/([^/]+)/`)
	pipUser     = regexp.MustCompile(`/(?:Library/)?Python/[0-9.]+/bin/|/\.local/bin/`)
)

// installer tells how a program was installed from where it really lives.
func installer(name, real string) (kind, command string) {
	switch {
	case name == "claude" && strings.Contains(real, "/.local/share/claude/"):
		if runtime.GOOS == "windows" {
			return "native", "irm https://claude.ai/install.ps1 | iex"
		}
		return "native", "curl -fsSL https://claude.ai/install.sh | bash"
	case nodeModules.MatchString(real):
		return "npm", "npm install -g " + nodeModules.FindStringSubmatch(real)[1]
	case brewCask.MatchString(real):
		return "brew-cask", "brew install --cask " + brewCask.FindStringSubmatch(real)[1]
	case brewCellar.MatchString(real):
		return "brew", "brew install " + brewCellar.FindStringSubmatch(real)[1]
	case pipxVenv.MatchString(real):
		return "pipx", "pipx install " + pipxVenv.FindStringSubmatch(real)[1]
	case uvTool.MatchString(real):
		return "uv", "uv tool install " + uvTool.FindStringSubmatch(real)[1]
	case strings.Contains(real, ".app/Contents/"):
		return "app", ""
	case pipUser.MatchString(real) && isPythonScript(real):
		// The package name is not recorded next to its script; it is
		// usually the program's own.
		return "pip", "python3 -m pip install --user " + name
	}
	if text := installText(name, runtime.GOOS); strings.Contains(text, "|") {
		return "script", text // its own install script
	}
	return "", ""
}

var (
	brewVersion = regexp.MustCompile(`/(?:Cellar|Caskroom)/[^/]+/([0-9][^/,]*)`)
	nodePackage = regexp.MustCompile(`^(.*/node_modules/(?:@[^/]+/)?[^/]+)/`)
)

// pathVersion reads a program's version from where it lives, without
// starting it: Homebrew keeps it in the path, npm in package.json.
func pathVersion(real string) string {
	if m := brewVersion.FindStringSubmatch(real); m != nil {
		return m[1]
	}
	if m := nodePackage.FindStringSubmatch(real); m != nil {
		var pkg struct {
			Version string `json:"version"`
		}
		if data, err := os.ReadFile(filepath.Join(filepath.FromSlash(m[1]), "package.json")); err == nil && json.Unmarshal(data, &pkg) == nil {
			return pkg.Version
		}
	}
	return ""
}

// isPythonScript reports whether a program starts with a python shebang.
func isPythonScript(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 128)
	n, _ := f.Read(head)
	return strings.HasPrefix(string(head[:n]), "#!") && strings.Contains(string(head[:n]), "python")
}

var versionTimeout = 10 * time.Second

func runVersion(ctx context.Context, path, pattern string) string {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = append(os.Environ(), "CODEAGENT_SYNC_NO_HOOKS=1")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	if m := regexp.MustCompile(pattern).FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}

// server is what an MCP server starts.
type server struct {
	Command string   `json:"command" toml:"command"`
	Args    []string `json:"args" toml:"args"`
}

func jsonServers(path string) map[string]server {
	var doc struct {
		MCP map[string]server `json:"mcpServers"`
	}
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &doc) == nil {
		return doc.MCP
	}
	return nil
}

func tomlServers(path string) map[string]server {
	var doc struct {
		MCP map[string]server `toml:"mcp_servers"`
	}
	if data, err := os.ReadFile(path); err == nil && toml.Unmarshal(data, &doc) == nil {
		return doc.MCP
	}
	return nil
}

// runners start a package named in their arguments.
var runners = map[string]bool{"npx": true, "bunx": true, "pnpx": true, "uvx": true}

// usedPrograms lists the programs the MCP servers of every agent and of the
// projects start, and the programs named like an installed skill or plugin.
func usedPrograms(d platform.Dirs) []Program {
	uses := map[string][]string{} // command -> what uses it
	runs := map[string][]string{} // command -> packages
	add := func(label string, servers map[string]server) {
		for name, s := range servers {
			if s.Command == "" {
				continue
			}
			uses[s.Command] = append(uses[s.Command], label+":"+name)
			if runners[strings.TrimSuffix(filepath.Base(s.Command), ".cmd")] {
				for _, arg := range s.Args {
					if !strings.HasPrefix(arg, "-") {
						runs[s.Command] = append(runs[s.Command], arg)
						break
					}
				}
			}
		}
	}
	add("claude", jsonServers(d.ClaudeJSON))
	add("codex", tomlServers(filepath.Join(d.Codex, "config.toml")))
	add("antigravity", jsonServers(filepath.Join(d.Home, ".gemini", "config", "mcp_config.json")))
	add("grok", tomlServers(filepath.Join(d.Home, ".grok", "config.toml")))
	found, _ := projects.Discover(d)
	for _, p := range found {
		add("project", jsonServers(filepath.Join(p.Dir, ".mcp.json")))
		add("project", tomlServers(filepath.Join(p.Dir, ".codex", "config.toml")))
	}

	var out []Program
	named := map[string]bool{}
	for command, users := range uses {
		if !filepath.IsAbs(command) && strings.ContainsAny(command, `/\`) {
			continue // relative to a working directory: part of an app
		}
		p := locate(command)
		p.For = uniqueSorted(users)
		p.Runs = uniqueSorted(runs[command])
		named[p.Name] = true
		out = append(out, p)
	}
	// A skill or plugin named like a program on PATH works with it
	// (notebooklm, crypt-sync): the other machines need that program too.
	for name, label := range skillNames(d) {
		if named[name] {
			continue
		}
		if p := locate(name); p.Found {
			p.For = []string{label + ":" + name}
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func uniqueSorted(in []string) []string {
	sort.Strings(in)
	var out []string
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}

var plainName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// skillNames returns the installed skills and plugins by name.
func skillNames(d platform.Dirs) map[string]string {
	out := map[string]string{}
	var doc struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	if data, err := os.ReadFile(filepath.Join(d.Claude, "plugins", "installed_plugins.json")); err == nil && json.Unmarshal(data, &doc) == nil {
		for id := range doc.Plugins {
			if name, _, _ := strings.Cut(id, "@"); plainName.MatchString(name) {
				out[name] = "plugin"
			}
		}
	}
	for _, dir := range []string{filepath.Join(d.Agents, "skills"), filepath.Join(d.Claude, "skills")} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if plainName.MatchString(e.Name()) {
				out[e.Name()] = "skill"
			}
		}
	}
	return out
}

// Save writes a machine's file.
func Save(stateDir string, m Machine) error {
	data, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	dir := filepath.Join(stateDir, Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	header := []byte("# How the agent tools are installed on this machine, written by codeagent-sync.\n")
	return platform.WriteFileAtomic(filepath.Join(dir, FileName(m.Name)), append(header, data...), 0o644)
}

// FileName is a machine's file name.
func FileName(machine string) string {
	return regexp.MustCompile(`[^A-Za-z0-9._-]`).ReplaceAllString(machine, "_") + ".yaml"
}

// Age returns how long ago a machine's file was written, or a very long
// time when it was not.
func Age(stateDir, machine string) time.Duration {
	fi, err := os.Stat(filepath.Join(stateDir, Dir, FileName(machine)))
	if err != nil {
		return 1 << 62
	}
	return time.Since(fi.ModTime())
}

// Current reports whether a machine's file was written in this Schema.
func Current(stateDir, machine string) bool {
	data, err := os.ReadFile(filepath.Join(stateDir, Dir, FileName(machine)))
	var m Machine
	return err == nil && yaml.Unmarshal(data, &m) == nil && m.Schema >= Schema
}

// Load reads every machine's file.
func Load(stateDir string) ([]Machine, error) {
	entries, err := os.ReadDir(filepath.Join(stateDir, Dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Machine
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".yaml" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(stateDir, Dir, e.Name()))
		if err != nil {
			continue
		}
		var m Machine
		if yaml.Unmarshal(data, &m) == nil && m.Name != "" {
			out = append(out, withOwnVersion(m))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// withOwnVersion gives a file written before Schema 2 its codeagent-sync
// tool entry, from the version in its header.
func withOwnVersion(m Machine) Machine {
	for _, t := range m.Tools {
		if t.Name == "codeagent-sync" {
			return m
		}
	}
	if m.CodeagentSync != "" {
		m.Tools = append(m.Tools, Program{Name: "codeagent-sync", Version: m.CodeagentSync, Found: true})
	}
	return m
}

// Missing is something another machine has that this one lacks, or has in
// another version.
type Missing struct {
	Program
	On       string  `json:"on"`                     // the machine that has it
	OnOS     string  `json:"on_os"`                  // its system
	Here     string  `json:"here,omitempty"`         // this machine's version, when only the version differs
	Newer    bool    `json:"newer"`                  // the other machine's version is the newer one
	By       string  `json:"suggested_by,omitempty"` // the tool here that works with it, when no machine has it
	SameKind bool    `json:"same_os"`                // the install command fits this system
	Tool     bool    `json:"tool"`                   // a provider or CodeAgent tool, not a program something uses
	Mine     Program `json:"-"`                      // this machine's, when only the version differs
}

// onPath reports whether a program can be started here by its name; tests
// replace it.
var onPath = func(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// Compare lists what the other machines have that this one lacks, and what
// this machine has in another version; of several machines the one with the
// newest version counts. A program this machine has but nothing here uses is
// not lacking.
func Compare(here Machine, others []Machine) []Missing {
	have := map[string]Program{}
	for _, p := range append(append([]Program{}, here.Tools...), here.Programs...) {
		if p.Found {
			have[p.Name] = p
		}
	}
	best := map[string]*Missing{}
	var order []string
	for _, m := range others {
		if m.Name == here.Name {
			continue
		}
		for i, list := range [][]Program{m.Tools, m.Programs} {
			for _, p := range list {
				if !p.Found {
					continue
				}
				cur, ok := best[p.Name]
				switch {
				case !ok:
					order = append(order, p.Name)
					best[p.Name] = &Missing{Program: p, On: m.Name, OnOS: m.OS, SameKind: m.OS == here.OS, Tool: i == 0}
				case p.Version != "" && (cur.Version == "" || util.CompareVersions(p.Version, cur.Version) > 0):
					tool := cur.Tool || i == 0
					*cur = Missing{Program: p, On: m.Name, OnOS: m.OS, SameKind: m.OS == here.OS, Tool: tool}
				case cur.Install == "" && p.Install != "" && m.Name == cur.On:
					cur.Install, cur.Installer = p.Install, p.Installer
				}
			}
		}
	}
	var out []Missing
	for _, name := range order {
		m := *best[name]
		mine, ok := have[name]
		switch {
		case !ok && onPath(name):
			continue
		case !ok:
		case m.Version != "" && mine.Version != "" && m.Version != mine.Version:
			m.Here, m.Mine = mine.Version, mine
			m.Newer = util.CompareVersions(m.Version, mine.Version) > 0
		default:
			continue
		}
		out = append(out, m)
	}
	return out
}
