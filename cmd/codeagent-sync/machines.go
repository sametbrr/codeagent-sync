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
// when it is older than machineRefresh. It needs the machine's name, which
// the first sync gives it.
func recordMachine(ctx context.Context, dirs platform.Dirs, force bool) (inventory.Machine, bool) {
	_, name, err := newEngine(dirs, nil, nil).LastSync()
	if err != nil || name == "" {
		return inventory.Machine{}, false
	}
	if !force && inventory.Age(dirs.State, name) < machineRefresh {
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
	return here, all, inventory.Compare(here, all)
}

func installHint(m inventory.Missing) string {
	switch {
	case m.Install != "" && m.SameKind:
		return m.Install
	case m.Install != "":
		return m.Install + " (as on " + m.OnOS + ")"
	}
	return "install it as on " + m.On
}

func (a *app) machinesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "machines",
		Short: "Show how Claude Code, Codex and the MCP programs are installed on each machine",
		Long: `Show how Claude Code, Codex and the programs MCP servers start are installed
on each machine — versions and install commands — and what this machine
lacks that another one has. Every machine keeps its own file in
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
			for _, m := range all {
				mark := ""
				if m.Name == here.Name {
					mark = " (this machine)"
				}
				a.printf("%s%s%s%s  %s/%s, updated %s ago\n", colorBold, m.Name, colorReset, mark, m.OS, m.Arch, ago(time.Since(m.Updated)))
				for _, p := range append(append([]inventory.Program{}, m.Tools...), m.Programs...) {
					state := p.Version
					if !p.Found {
						state = "not installed"
					}
					if p.Installer != "" {
						state = strings.TrimSpace(state + " via " + p.Installer)
					}
					uses := ""
					if len(p.For) > 0 {
						uses = colorDim + " for " + strings.Join(p.For, ", ") + colorReset
					}
					a.printf("    %-16s %s%s\n", p.Name, strings.TrimSpace(state+uses), "")
				}
			}
			if len(missing) == 0 {
				if len(all) > 1 {
					a.success("This machine has everything the others have.")
				}
				return nil
			}
			a.printf("\n%sMissing or different here:%s\n", colorBold, colorReset)
			for _, m := range missing {
				if m.Here != "" {
					a.printf("    %-16s %s here, %s on %s\n", m.Name, m.Here, m.Version, m.On)
					continue
				}
				a.printf("    %-16s %s\n", m.Name, installHint(m))
			}
			return nil
		},
	}
}

// machineFindings reports for doctor what this machine lacks.
func machineFindings(ctx context.Context, dirs platform.Dirs) []finding {
	here, _, missing := missingHere(ctx, dirs)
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
	for _, m := range missing {
		if m.Here != "" {
			out = append(out, finding{"machines", "ok", fmt.Sprintf("%s is %s here, %s on %s", m.Name, m.Here, m.Version, m.On)})
			continue
		}
		out = append(out, finding{"machines", "warn", fmt.Sprintf("%s is on %s but not here: %s", m.Name, m.On, installHint(m))})
	}
	return out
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
