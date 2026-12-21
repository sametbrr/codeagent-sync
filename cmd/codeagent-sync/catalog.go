package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/sametbrr/codeagent-sync/internal/platform"
	"github.com/sametbrr/codeagent-sync/internal/structured"
)

type agentConfig struct{ dir, file, format string }

func agents(d platform.Dirs) map[string]agentConfig {
	ag := filepath.Join(d.Home, ".gemini", "config")
	gr := filepath.Join(d.Home, ".grok")
	return map[string]agentConfig{
		"claude":      {d.Claude, d.ClaudeJSON, structured.ClaudeMCP},
		"codex":       {d.Codex, filepath.Join(d.Codex, "config.toml"), structured.CodexConfig},
		"grok":        {gr, filepath.Join(gr, "config.toml"), structured.GrokMCP},
		"antigravity": {ag, filepath.Join(ag, "mcp_config.json"), structured.ClaudeMCP},
		"hub":         {d.Agents, filepath.Join(d.State, "gateway.local.json"), structured.ClaudeMCP},
	}
}

type servers map[string]map[string]any

func (c agentConfig) read() ([]byte, servers, error) {
	b, e := os.ReadFile(c.file)
	if e != nil && !os.IsNotExist(e) {
		return nil, nil, e
	}
	var doc struct {
		Servers servers        `json:"mcpServers" toml:"mcp_servers"`
		Plugins map[string]any `toml:"plugins"`
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if c.format == structured.ClaudeMCP {
			e = json.Unmarshal(b, &doc)
		} else {
			e = toml.Unmarshal(b, &doc)
		}
		if e != nil {
			return nil, nil, fmt.Errorf("invalid configuration in %s", c.file)
		}
	}
	return b, doc.Servers, nil
}

func (a *app) catalog() error {
	d, e := platform.LocalDirs()
	if e != nil {
		return e
	}
	rows := map[string][]string{}
	for name, c := range agents(d) {
		b, ss, e := c.read()
		if e != nil {
			return e
		}
		for n := range ss {
			rows["mcp:"+n] = append(rows["mcp:"+n], name)
		}
		for _, kind := range []string{"skill", "plugin"} {
			dir := filepath.Join(c.dir, kind+"s")
			entries, e := os.ReadDir(dir)
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			for _, f := range entries {
				markers := []string{"SKILL.md"}
				if kind == "plugin" {
					markers = []string{"plugin.json", ".claude-plugin/plugin.json", ".codex-plugin/plugin.json", ".antigravity-plugin/plugin.json", ".grok-plugin/plugin.json"}
				}
				for _, m := range markers {
					if fi, e := os.Stat(filepath.Join(dir, f.Name(), m)); e == nil && fi.Mode().IsRegular() {
						key := kind + ":" + f.Name()
						rows[key] = append(rows[key], name)
						break
					}
				}
			}
		}
		var p struct {
			Plugins map[string]any `json:"plugins" toml:"plugins"`
		}
		switch name {
		case "claude":
			b, e = os.ReadFile(filepath.Join(c.dir, "plugins", "installed_plugins.json"))
			if e == nil {
				e = json.Unmarshal(b, &p)
			} else if os.IsNotExist(e) {
				e = nil
			}
		case "codex":
			e = toml.Unmarshal(b, &p)
		}
		if e != nil {
			return fmt.Errorf("cannot read %s plugin registry", name)
		}
		for n := range p.Plugins {
			rows["plugin:"+n] = append(rows["plugin:"+n], name)
		}
	}
	var keys []string
	for k, v := range rows {
		keys = append(keys, k)
		sort.Strings(v)
	}
	if a.jsonOut {
		return json.NewEncoder(a.out).Encode(rows)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a.printf("%-42s %s\n", k, strings.Join(rows[k], ", "))
	}
	return nil
}

var catalogID = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func (a *app) distribute(id, from, to string, yes bool) error {
	d, e := platform.LocalDirs()
	if e != nil {
		return e
	}
	cfg := agents(d)
	if to == "all" && from == "hub" {
		if !strings.HasPrefix(id, "skill:") && !strings.HasPrefix(id, "plugin:") && id != "mcp:codeagent-gateway" {
			return errors.New("distribute the gateway instead of duplicating individual servers")
		}
		var targets []string
		for _, agent := range []string{"claude", "codex", "antigravity", "grok"} {
			if strings.HasPrefix(id, "plugin:") && (agent == "claude" || agent == "codex") {
				continue
			}
			if fi, err := os.Stat(cfg[agent].dir); err == nil && fi.IsDir() {
				targets = append(targets, agent)
			}
		}
		if len(targets) == 0 {
			return errors.New("no compatible agent installed")
		}
		approved, err := a.confirm(fmt.Sprintf("Share %s with %s including executable content?", id, strings.Join(targets, ", ")), false, yes)
		if err != nil || !approved {
			return err
		}
		var failures []error
		for _, agent := range targets {
			if err := a.distribute(id, from, agent, true); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", agent, err))
			} else {
				a.printf("%s: %s available\n", agent, id)
			}
		}
		return errors.Join(failures...)
	}
	src, dst := cfg[from], cfg[to]
	kind, name, ok := strings.Cut(id, ":")
	if !ok || !catalogID.MatchString(name) || strings.HasSuffix(name, ".") || src.dir == "" || dst.dir == "" || from == to {
		return errors.New("use kind:name and distinct --from/--to values: claude, codex, grok, antigravity, hub")
	}
	if to != "hub" {
		if fi, e := os.Stat(dst.dir); e != nil || !fi.IsDir() {
			return fmt.Errorf("%s is not installed", to)
		}
	}
	confirmed, e := a.confirm(fmt.Sprintf("Share %s from %s with %s, including executable content and any inline secrets?", id, from, to), false, yes)
	if e != nil || !confirmed {
		return e
	}
	eng := newEngine(d, nil, nil)
	return eng.WithLock(func() error {
		var path string
		var write func() error
		switch kind {
		case "mcp":
			_, ss, e := src.read()
			if e != nil {
				return e
			}
			s := ss[name]
			if name == "codeagent-gateway" && from == "hub" {
				exe, e := os.Executable()
				if e != nil {
					return e
				}
				if launcher := os.Getenv(launcherEnv); filepath.IsAbs(launcher) {
					if fi, err := os.Stat(launcher); err == nil && fi.Mode().IsRegular() {
						exe = launcher
					}
				}
				s = map[string]any{"command": exe, "args": []string{"gateway"}}
			}
			if s == nil {
				return fmt.Errorf("unknown server %s", name)
			}
			b, existing, e := dst.read()
			if e != nil {
				return e
			}
			if current, ok := existing[name]; ok {
				if name == "codeagent-gateway" && from == "hub" {
					delete(current, "type")
					x, _ := json.Marshal(current)
					y, _ := json.Marshal(s)
					if bytes.Equal(x, y) {
						return nil
					}
				}
				return errors.New("destination already has this server")
			}
			out, e := addServer(b, name, s, from, to, dst)
			if e != nil {
				return e
			}
			path = platform.LinkTarget(dst.file)
			write = func() error { return platform.WriteFileAtomic(path, out, 0600) }
		case "skill", "plugin":
			if kind == "plugin" && (to == "claude" || to == "codex") {
				return errors.New("use native marketplace sharing for Claude Code and Codex")
			}
			target := filepath.Join(src.dir, kind+"s", name)
			if kind == "skill" && from == "codex" {
				target = filepath.Join(d.Agents, "skills", name)
			}
			marker := "SKILL.md"
			if kind == "plugin" {
				marker = "plugin.json"
			}
			if fi, e := os.Stat(filepath.Join(target, marker)); e != nil || !fi.Mode().IsRegular() {
				return fmt.Errorf("missing %s in %s", marker, target)
			}
			if kind == "skill" && to == "antigravity" {
				if _, err := os.Lstat(filepath.Join(dst.dir, "skills", name)); err == nil {
					return errors.New("a local Antigravity skill takes precedence")
				}
			}
			if kind == "skill" && (to == "codex" || to == "antigravity") {
				dst = cfg["hub"]
			}
			path = filepath.Join(dst.dir, kind+"s", name)
			if fi, e := os.Stat(path); e == nil {
				srcInfo, e := os.Stat(target)
				if e == nil && os.SameFile(fi, srcInfo) {
					return nil
				}
				return errors.New("destination already exists")
			}
			rel, e := filepath.Rel(filepath.Dir(path), target)
			if e != nil {
				return e
			}
			write = func() error { _, e := platform.CreateLink(path, filepath.ToSlash(rel), true); return e }
		default:
			return errors.New("expected skill, plugin or mcp")
		}
		backup, e := eng.StartBackup("share " + id)
		if e != nil {
			return e
		}
		defer func() { _ = backup.Close() }()
		if e = backup.Save(path); e != nil {
			return e
		}
		return write()
	})
}

// Translate only the common transport subset. Never silently discard a
// client's disabled flag, permission policy, authentication or environment.
func addServer(b []byte, name string, s map[string]any, from, to string, dst agentConfig) ([]byte, error) {
	m := map[string]any{}
	for k, v := range s {
		switch k {
		case "type":
			if v != "stdio" && v != "http" {
				return nil, errors.New("unsupported MCP transport")
			}
			continue
		case "command", "args", "env", "url":
		case "serverUrl":
			k = "url"
		case "headers", "http_headers":
			k = "headers"
			if to == "codex" {
				k = "http_headers"
			}
		case "enabled":
			if v != true {
				return nil, errors.New("source disabled")
			}
			continue
		case "disabled":
			if v != false {
				return nil, errors.New("source disabled")
			}
			continue
		default:
			return nil, fmt.Errorf("cannot translate %s field %q", from, k)
		}
		if _, ok := m[k]; ok {
			return nil, errors.New("duplicate transport field")
		}
		m[k] = v
	}
	_, remote := m["url"]
	_, local := m["command"]
	if local == remote {
		return nil, errors.New("expected exactly one command or URL")
	}
	if to == "hub" {
		if name == "codeagent-gateway" {
			return nil, errors.New("reserved gateway name")
		}
		if _, err := transport(m); err != nil {
			return nil, err
		}
	}
	if to == "antigravity" && remote {
		m["serverUrl"] = m["url"]
		delete(m, "url")
	}
	if to == "claude" {
		m["type"] = "stdio"
		if remote {
			m["type"] = "http"
		}
	}
	var snippet []byte
	var e error
	if dst.format == structured.ClaudeMCP {
		snippet, e = json.Marshal(map[string]servers{"mcpServers": {name: m}})
	} else {
		snippet, e = toml.Marshal(map[string]servers{"mcp_servers": {name: m}})
	}
	if e != nil {
		return nil, e
	}
	f, _ := structured.Get(dst.format)
	old, e := f.Project(b)
	if e != nil {
		return nil, e
	}
	extra, e := f.Project(snippet)
	if e != nil {
		return nil, e
	}
	return f.Apply(b, append(old, extra...), nil)
}
