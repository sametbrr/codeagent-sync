package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sametbrr/codeagent-sync/internal/inventory"
	"github.com/sametbrr/codeagent-sync/internal/platform"
	"github.com/sametbrr/codeagent-sync/internal/tools"
)

// runInstall runs an install command; tests replace it.
var runInstall = func(ctx context.Context, argv []string, in io.Reader, out, errOut io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	return cmd.Run()
}

// installGOOS is the system install commands are chosen for; tests replace it.
var installGOOS = runtime.GOOS

// lacking lists what this machine lacks: what another machine has, and the
// agent tools whose configuration is synced here though the tool is not
// installed (On is empty for those).
func lacking(dirs platform.Dirs, here inventory.Machine, all []inventory.Machine) []inventory.Missing {
	out := inventory.Compare(here, all)
	listed := map[string]bool{}
	for _, m := range out {
		listed[m.Name] = true
	}
	for _, t := range here.Tools {
		if t.Name != tools.Antigravity || t.Found || listed[t.Name] {
			continue
		}
		// Synced files of Antigravity are here, the application is not.
		if _, err := os.Stat(filepath.Join(dirs.Home, ".gemini", "config", "mcp_config.json")); err == nil {
			out = append(out, inventory.Missing{Program: t, OnOS: here.OS, SameKind: true, Tool: true})
		}
	}
	return out
}

// installStep is what install does, or would do, for one program.
type installStep struct {
	Name    string `json:"name"`
	On      string `json:"on,omitempty"`
	Command string `json:"command,omitempty"`
	Status  string `json:"status"` // available, installed, failed, needs, manual
	Detail  string `json:"detail,omitempty"`

	argv []string
}

// planInstall tells how a missing program gets onto this machine.
func planInstall(m inventory.Missing) installStep {
	step := installStep{Name: m.Name, On: m.On}
	cmd, ok := inventory.InstallCommand(m.Program, installGOOS)
	switch {
	case !ok && inventory.Manual(m.Name) != "":
		step.Status, step.Detail = "manual", "download it from "+inventory.Manual(m.Name)
	case !ok && m.Install != "":
		step.Status, step.Detail = "manual", "run it yourself: "+m.Install
	case !ok && m.On != "":
		step.Status, step.Detail = "manual", "install it as on "+m.On
	case !ok:
		step.Status, step.Detail = "manual", "no install command is known for it"
	default:
		step.Command, step.argv, step.Status = cmd.Text, cmd.Argv, "available"
		if _, err := exec.LookPath(cmd.Needs); err != nil {
			step.Status, step.Detail = "needs", cmd.Needs+" has to be installed first"
		}
	}
	return step
}

func (a *app) installCmd() *cobra.Command {
	var yes, dryRun bool
	cmd := &cobra.Command{
		Use:   "install [name...]",
		Short: "Install what another machine has and this one lacks",
		Long: `Install the agent tools and MCP programs this machine lacks: what another
machine has (see codeagent-sync machines), and Antigravity when its synced
configuration is here but the application is not. Every command is shown
and asked about first; --yes answers for all of them.

codeagent-sync installs Claude Code, Codex, Antigravity, codeagent-kit and
itself with its own commands. For anything else it runs the command the
other machine recorded only when that is a plain package install (npm,
Homebrew, pipx, uv, pip); other commands are shown for you to run.

Name programs to install only those; a program codeagent-sync knows can be
named even when no other machine has it.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, err := platform.LocalDirs()
			if err != nil {
				return err
			}
			ctx := runContext(cmd)
			_, _, missing := missingHere(ctx, dirs)
			var steps []installStep
			if len(args) == 0 {
				for _, m := range missing {
					if m.Here == "" {
						steps = append(steps, planInstall(m))
					}
				}
			}
			for _, name := range args {
				found := false
				for _, m := range missing {
					if m.Name == name && m.Here == "" {
						steps, found = append(steps, planInstall(m)), true
					}
				}
				if !found && inventory.Known(name) {
					steps, found = append(steps, planInstall(inventory.Missing{Program: inventory.Program{Name: name}})), true
				}
				if !found {
					return fmt.Errorf("%s is not something this machine lacks; see: codeagent-sync machines", name)
				}
			}

			ask := !dryRun && (yes || a.interactive())
			failed, installed := 0, 0
			for i := range steps {
				s := &steps[i]
				if s.Status != "available" {
					a.printf("%s!%s %-16s %s\n", colorYellow, colorReset, s.Name, s.Detail)
					continue
				}
				if !ask {
					a.printf("  %-16s %s\n", s.Name, s.Command)
					continue
				}
				ok, err := a.confirm(fmt.Sprintf("Install %s with: %s ?", s.Name, s.Command), true, yes)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				a.printf("%s→%s %s\n", colorCyan, colorReset, s.Command)
				// The installer's own output is not part of a JSON result.
				out := a.out
				if a.jsonOut || a.quiet {
					out = a.errOut
				}
				if err := runInstall(ctx, s.argv, a.in, out, a.errOut); err != nil {
					s.Status, s.Detail = "failed", err.Error()
					failed++
					a.warn("%s was not installed: %v", s.Name, err)
					continue
				}
				s.Status = "installed"
				installed++
				a.success("Installed %s.", s.Name)
			}
			if installed > 0 {
				recordMachine(ctx, dirs, true)
			}
			if a.jsonOut {
				if steps == nil {
					steps = []installStep{}
				}
				enc := json.NewEncoder(a.out)
				enc.SetIndent("", "  ")
				if err := enc.Encode(map[string]any{"dry_run": !ask, "install": steps}); err != nil {
					return err
				}
			}
			switch {
			case len(steps) == 0:
				a.success("This machine lacks nothing the others have.")
			case installed > 0:
				a.info("Run codeagent-sync sync to set up the MCP servers that waited for them.")
			case !ask && !dryRun && hasStatus(steps, "available"):
				a.info("To install them: codeagent-sync install --yes")
			}
			if failed > 0 {
				return exitError{1}
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "install without asking")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be installed without installing anything")
	return cmd
}

func hasStatus(steps []installStep, status string) bool {
	for _, s := range steps {
		if s.Status == status {
			return true
		}
	}
	return false
}

// installHint tells how to get a missing program: with install when it can
// run the command, otherwise by hand.
func installHint(m inventory.Missing) string {
	s := planInstall(m)
	if s.Command != "" && s.Status == "available" {
		return "codeagent-sync install " + m.Name + " (runs: " + s.Command + ")"
	}
	if s.Command != "" {
		return s.Command + " (" + s.Detail + ")"
	}
	return strings.TrimPrefix(s.Detail, "run it yourself: ")
}

// missingText says where a missing program is known from.
func missingText(m inventory.Missing) string {
	if m.On == "" {
		return fmt.Sprintf("the configuration of %s is synced here but it is not installed", m.Name)
	}
	return fmt.Sprintf("%s is on %s but not here", m.Name, m.On)
}
