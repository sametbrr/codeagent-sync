package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sametbrr/codeagent-sync/internal/inventory"
	"github.com/sametbrr/codeagent-sync/internal/platform"
)

// machineRefresh is how often a sync rewrites this machine's file.
const machineRefresh = 12 * time.Hour

// recordMachine writes this machine's file: always when force, otherwise
// when it is older than machineRefresh or was written by an older version. It needs the machine's name, which
// the first sync gives it.
func recordMachine(ctx context.Context, dirs platform.Dirs, force bool) (inventory.Machine, bool) {
	_, name, err := newEngine(dirs, nil, nil).LastSync()
	if err != nil || name == "" {
		return inventory.Machine{}, false
	}
	if !force && inventory.Age(dirs.State, name) < machineRefresh && inventory.Current(dirs.State, name) {
		return inventory.Machine{}, false
	}
	m := inventory.Collect(ctx, dirs, name, version)
	if inventory.Save(dirs.State, m) != nil {
		return m, false
	}
	return m, true
}

// missingHere compares this machine with the others.
func missingHere(ctx context.Context, dirs platform.Dirs) (inventory.Machine, []inventory.Machine, []inventory.Missing) {
	here, _ := recordMachine(ctx, dirs, true)
	all, _ := inventory.Load(dirs.State)
	// Gateway membership stays local and never enters the synced machine file.
	if here.Name != "" {
		here.Programs = append(here.Programs, gatewayPrograms(dirs)...)
		for i := range all {
			if all[i].Name == here.Name {
				all[i] = here
			}
		}
	}
	return here, all, lacking(dirs, here, all)
}

func (a *app) machinesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "machines",
		Short: "Show how the providers, CodeAgent tools and MCP programs are installed on each machine",
		Long: `Show how the providers (Claude Code, Codex, Antigravity and its command line
agy, Grok), the CodeAgent tools (sync, kit, router) and the programs that
MCP servers, skills and plugins use are installed on each machine —
versions and install commands — and what this machine lacks or has older
lacks that another one has; codeagent-sync install installs it. Every machine keeps its own file in
~/.codeagent-sync/machines/, which syncs; syncs refresh it twice a day.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, err := platform.LocalDirs()
			if err != nil {
				return err
			}
			here, all, missing := missingHere(runContext(cmd), dirs)
			if a.jsonOut {
				enc := json.NewEncoder(a.out)
				enc.SetIndent("", "  ")
				return enc.Encode(map[string]any{"machines": all, "missing_here": missing})
			}
			if here.Name == "" {
				a.info("This machine gets its name with its first sync (codeagent-sync init).")
			}
			// A tool no machine has is not listed: not everyone uses every tool.
			anywhere := map[string]bool{}
			for _, m := range all {
				for _, t := range m.Tools {
					anywhere[t.Name] = anywhere[t.Name] || t.Found
				}
			}
			for _, m := range all {
				mark := ""
				if m.Name == here.Name {
					mark = " (this machine)"
				}
				a.printf("%s%s%s%s  %s/%s, updated %s ago\n", colorBold, m.Name, colorReset, mark, m.OS, m.Arch, ago(time.Since(m.Updated)))
				for i, p := range append(append([]inventory.Program{}, m.Tools...), m.Programs...) {
					if i < len(m.Tools) && !anywhere[p.Name] {
						continue
					}
					state := p.Version
					if !p.Found {
						state = "not installed"
					}
					if p.Installer != "" {
						state = strings.TrimSpace(state + " via " + p.Installer)
					}
					uses := ""
					if len(p.Runs) > 0 {
						uses = colorDim + " running " + strings.Join(p.Runs, ", ") + colorReset
					}
					if len(p.For) > 0 {
						uses += colorDim + " for " + strings.Join(p.For, ", ") + colorReset
					}
					a.printf("    %-16s %s%s\n", p.Name, strings.TrimSpace(state+uses), "")
				}
			}
			if len(missing) == 0 {
				if len(all) > 1 {
					a.success("This machine has everything the others have.")
				}
				for _, w := range outdatedFiles(here, all) {
					a.warn("%s", w)
				}
				return nil
			}
			a.printf("\n%sMissing or different here:%s\n", colorBold, colorReset)
			todo := false
			for _, m := range missing {
				todo = todo || actionable(m)
				switch {
				case m.Here == "":
					a.printf("    %-16s %s\n", m.Name, installHint(m))
				case m.Newer:
					a.printf("    %-16s %s here, %s on %s: %s\n", m.Name, m.Here, m.Version, m.On, installHint(m))
				default:
					a.printf("    %-16s %s here, %s on %s (newer here)\n", m.Name, m.Here, m.Version, m.On)
				}
			}
			if todo {
				a.info("To install and update them: codeagent-sync install")
			}
			for _, w := range outdatedFiles(here, all) {
				a.warn("%s", w)
			}
			return nil
		},
	}
}

// machineFindings reports for doctor what this machine lacks.
func machineFindings(ctx context.Context, dirs platform.Dirs) []finding {
	here, all, missing := missingHere(ctx, dirs)
	skip := loadChoices(dirs.State).Skip
	var out []finding
	for _, p := range here.Programs {
		for _, route := range p.For {
			if !strings.HasPrefix(route, "gateway:") {
				continue
			}
			state, msg := "ok", "command found via gateway"
			if !p.Found {
				state, msg = "warn", "gateway command unavailable"
			}
			out = append(out, finding{"gateway", state, strings.TrimPrefix(route, "gateway:") + ": " + msg + " (" + p.Name + ")"})
		}
	}
	for _, t := range here.Tools {
		switch {
		case t.Name == "claude" || t.Name == "codex": // checked with their settings
		case !t.Found:
			// Not everyone uses every tool: one that is not here is only
			// mentioned when the user said so.
			if _, skipped := skip[t.Name]; skipped {
				out = append(out, finding{"tools", "ok", t.Name + " is not wanted on this machine (codeagent-sync install " + t.Name + " installs it anyway)"})
			}
		default:
			how := strings.TrimSpace(t.Version + " via " + t.Installer)
			if t.Installer == "" {
				how = strings.TrimSpace(t.Version + " at " + t.Path)
			}
			out = append(out, finding{"tools", "ok", t.Name + " " + how})
		}
	}
	for _, m := range missing {
		switch {
		case m.Here == "":
			out = append(out, finding{"machines", "warn", missingText(m) + ": " + installHint(m)})
		case m.Newer:
			out = append(out, finding{"machines", "warn", fmt.Sprintf("%s is older here (%s, %s on %s): %s", m.Name, m.Here, m.Version, m.On, installHint(m))})
		default:
			out = append(out, finding{"machines", "ok", fmt.Sprintf("%s is %s here, %s on %s", m.Name, m.Here, m.Version, m.On)})
		}
	}
	for _, w := range outdatedFiles(here, all) {
		out = append(out, finding{"machines", "warn", w})
	}
	return out
}

// outdatedFiles names the machines whose file was written by an older
// codeagent-sync, which records less: what they have that it did not
// record cannot be compared.
func outdatedFiles(here inventory.Machine, all []inventory.Machine) []string {
	var out []string
	for _, m := range all {
		if m.Name != here.Name && m.Schema < inventory.Schema {
			out = append(out, fmt.Sprintf("%s was last recorded by codeagent-sync %s, which does not record every provider and tool; update it there (codeagent-sync update) and sync both machines", m.Name, m.CodeagentSync))
		}
	}
	return out
}

// heldHint tells what a held MCP server waits for, from what the other
// machines recorded about the program it starts.
func heldHint(here inventory.Machine, all []inventory.Machine, item string) string {
	name := item[strings.LastIndex(item, ".")+1:]
	for _, m := range all {
		if m.Name == here.Name {
			continue
		}
		for _, p := range append(append([]inventory.Program{}, m.Tools...), m.Programs...) {
			for _, use := range p.For {
				if use[strings.Index(use, ":")+1:] != name {
					continue
				}
				if i := strings.Index(p.Path, ".app/"); i > 0 {
					return name + " needs the application " + filepath.Base(p.Path[:i+4])
				}
				return name + " needs " + p.Name + ": " + installHint(inventory.Missing{Program: p, On: m.Name, OnOS: m.OS, SameKind: m.OS == here.OS})
			}
		}
	}
	return ""
}

// gatewayPrograms checks executable availability without starting arbitrary
// server commands or copying their arguments and credentials to inventory.
func gatewayPrograms(d platform.Dirs) []inventory.Program {
	configs := agents(d)
	linked := false
	for _, agent := range []string{"claude", "codex", "antigravity", "grok"} {
		_, servers, err := configs[agent].read()
		if err != nil {
			continue
		}
		s := servers["codeagent-gateway"]
		cmd, _ := s["command"].(string)
		args, _ := s["args"].([]any)
		if s["disabled"] == true || s["enabled"] == false || len(args) != 1 || args[0] != "gateway" || strings.TrimSuffix(filepath.Base(cmd), ".exe") != "codeagent-sync" {
			continue
		}
		if _, err := exec.LookPath(cmd); err == nil {
			linked = true
			break
		}
	}
	if !linked {
		return nil
	}
	_, servers, err := configs["hub"].read()
	if err != nil {
		return nil
	}
	var out []inventory.Program
	for name, s := range servers {
		cmd, _ := s["command"].(string)
		if cmd == "" {
			continue
		}
		path, err := exec.LookPath(cmd)
		out = append(out, inventory.Program{Name: filepath.Base(cmd), Path: path, Found: err == nil, For: []string{"gateway:" + name}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].For[0] < out[j].For[0] })
	return out
}
