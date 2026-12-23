package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sametbrr/codeagent-sync/internal/inventory"
	"github.com/sametbrr/codeagent-sync/internal/platform"
	"github.com/sametbrr/codeagent-sync/internal/util"
)

// runInstall runs an install command; tests replace it.
var runInstall = func(ctx context.Context, argv []string, in io.Reader, out, errOut io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	return cmd.Run()
}

// installGOOS is the system install commands are chosen for; tests replace it.
var installGOOS = runtime.GOOS

// latestRelease is replaced by tests.
var latestRelease = getLatestRelease

// reexecEnv marks the run that follows this program updating itself.
const reexecEnv = "CODEAGENT_SYNC_UPDATED"

var releaseVersion = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// toolChoicesFile keeps what the user decided about tools on this machine;
// it does not sync, so every machine has its own choices.
const toolChoicesFile = "tools.local.json"

// toolChoices are this machine's decisions about tools.
type toolChoices struct {
	Skip  map[string]time.Time `json:"skip,omitempty"`  // not wanted here: never offered again
	Asked map[string]time.Time `json:"asked,omitempty"` // suggestions asked about once
}

func loadChoices(stateDir string) toolChoices {
	var c toolChoices
	if data, err := os.ReadFile(filepath.Join(stateDir, toolChoicesFile)); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	if c.Skip == nil {
		c.Skip = map[string]time.Time{}
	}
	if c.Asked == nil {
		c.Asked = map[string]time.Time{}
	}
	return c
}

func saveChoices(stateDir string, c toolChoices) error {
	return saveJSON(filepath.Join(stateDir, toolChoicesFile), c)
}

// lacking lists what this machine lacks: what another machine has, and the
// agent tools whose configuration is synced here though the tool is not
// installed (On is empty for those). What the user does not want on this
// machine is left out.
func lacking(dirs platform.Dirs, here inventory.Machine, all []inventory.Machine) []inventory.Missing {
	found := inventory.Compare(here, all)
	listed := map[string]bool{}
	for _, m := range found {
		listed[m.Name] = true
	}
	for _, t := range here.Tools {
		if t.Name != "agy" || t.Found || listed[t.Name] {
			continue
		}
		// Synced files of Antigravity are here, its command line is not.
		if _, err := os.Stat(filepath.Join(dirs.Home, ".gemini", "config", "mcp_config.json")); err == nil {
			found = append(found, inventory.Missing{Program: t, OnOS: here.OS, SameKind: true, Tool: true})
		}
	}
	skip := loadChoices(dirs.State).Skip
	var out []inventory.Missing
	for _, m := range found {
		if _, skipped := skip[m.Name]; !skipped || m.Here != "" {
			out = append(out, m)
		}
	}
	return out
}

// suggested lists the tools that work with a tool this machine has, that
// no machine has yet, and that the user was not asked about: they are
// offered once, not reported as missing.
func suggested(dirs platform.Dirs, here inventory.Machine, missing []inventory.Missing) []inventory.Missing {
	choices := loadChoices(dirs.State)
	listed := map[string]bool{}
	for _, m := range missing {
		listed[m.Name] = true
	}
	var out []inventory.Missing
	for name, by := range inventory.Suggested(here) {
		_, skipped := choices.Skip[name]
		_, asked := choices.Asked[name]
		if !listed[name] && !skipped && !asked {
			out = append(out, inventory.Missing{Program: inventory.Program{Name: name}, By: by, OnOS: here.OS, SameKind: true, Tool: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// installStep is what install does, or would do, for one program.
type installStep struct {
	Name    string `json:"name"`
	Action  string `json:"action"` // install or update
	On      string `json:"on,omitempty"`
	Here    string `json:"here,omitempty"`         // this machine's version, for an update
	Version string `json:"version,omitempty"`      // the version the other machine has
	By      string `json:"suggested_by,omitempty"` // the tool here it works with, when no machine has it
	Command string `json:"command,omitempty"`
	Status  string `json:"status"` // available, installed, failed, needs, manual, skipped
	Detail  string `json:"detail,omitempty"`

	argv []string
	self bool // codeagent-sync updating itself
}

// actionable reports whether install does something about a difference:
// a program missing here, or older here than on another machine.
func actionable(m inventory.Missing) bool { return m.Here == "" || m.Newer }

// planInstall tells how a missing or older program gets onto this machine.
func planInstall(m inventory.Missing) installStep {
	step := installStep{Name: m.Name, Action: "install", On: m.On, Version: m.Version, By: m.By}
	var cmd inventory.Command
	var ok bool
	if m.Here != "" {
		step.Action, step.Here = "update", m.Here
		cmd, ok = inventory.UpgradeCommand(m.Mine, m.Version, installGOOS)
		step.self = m.Name == "codeagent-sync"
	} else {
		cmd, ok = inventory.InstallCommand(m.Program, installGOOS, m.SameKind)
	}
	switch {
	case ok:
		step.Command, step.argv, step.Status = cmd.Text, cmd.Argv, "available"
		if _, err := exec.LookPath(cmd.Needs); err != nil && !step.self {
			step.Status, step.Detail = "needs", cmd.Needs+" has to be installed first"
		}
	case step.Action == "update":
		step.Status, step.Detail = "manual", "update it the way it was installed here"
	case inventory.Manual(m.Name) != "":
		step.Status, step.Detail = "manual", "download it from "+inventory.Manual(m.Name)
	case m.Install != "":
		step.Status, step.Detail = "manual", "run it yourself: "+m.Install
	case m.On != "":
		step.Status, step.Detail = "manual", "install it as on "+m.On
	default:
		step.Status, step.Detail = "manual", "no install command is known for it"
	}
	return step
}

// ownUpdate is the step that updates codeagent-sync itself, when a release
// or another machine is newer than this program. It comes before every
// other step: the newer program may know more about what is missing.
func ownUpdate(missing []inventory.Missing) (installStep, bool) {
	if os.Getenv(reexecEnv) != "" || !releaseVersion.MatchString(version) {
		return installStep{}, false
	}
	here := strings.TrimPrefix(version, "v")
	step := installStep{Name: "codeagent-sync", Action: "update", Here: here, Command: "codeagent-sync update", Status: "available", self: true}
	for _, m := range missing {
		if m.Name == "codeagent-sync" && util.CompareVersions(m.Version, here) > 0 {
			step.Version, step.On = m.Version, m.On
		}
	}
	if rel, err := latestRelease(); err == nil {
		if latest := strings.TrimPrefix(rel.TagName, "v"); util.CompareVersions(latest, here) > 0 && util.CompareVersions(latest, step.Version) > 0 {
			step.Version, step.On = latest, ""
		}
	}
	return step, step.Version != ""
}

func (a *app) installCmd() *cobra.Command {
	var yes, dryRun, skip bool
	cmd := &cobra.Command{
		Use:   "install [name...]",
		Short: "Install and update what this machine lacks or has in an older version",
		Long: `Bring this machine level with the others: install the providers, CodeAgent
tools and programs another machine has and this one lacks, and update those
that are older here (see codeagent-sync machines). Every command is shown
and asked about first; --yes answers for all of them.

codeagent-sync updates itself first when a newer release exists, and then
starts again as the new version. A program is installed the way the other
machine installed it when that is a plain package install (npm, Homebrew,
pipx, uv, pip), which never goes through a shell. Otherwise the command of
the tool catalog is used (the built-in tools, and yours in
~/.codeagent-sync/tools.yaml). Anything else is shown for you to run. An
update goes through the installer the program was installed with here.

A tool that works with one you have (codeagent-kit with codeagent-sync,
codeagent-router with the kit) and that none of your machines has is
offered once, in a terminal. Answer no to an install, or pass --skip with
names, and this machine is not offered that tool again; naming it installs
it anyway. These choices stay on this machine.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, err := platform.LocalDirs()
			if err != nil {
				return err
			}
			ctx := runContext(cmd)
			choices := loadChoices(dirs.State)
			if skip {
				if len(args) == 0 {
					return errors.New("--skip needs the names of the tools this machine should not be offered")
				}
				for _, name := range args {
					choices.Skip[name] = time.Now()
					a.success("%s is not offered on this machine again; codeagent-sync install %s installs it anyway.", name, name)
				}
				return saveChoices(dirs.State, choices)
			}
			// Naming a tool takes back that it was not wanted.
			for _, name := range args {
				if _, ok := choices.Skip[name]; ok {
					delete(choices.Skip, name)
					if err := saveChoices(dirs.State, choices); err != nil {
						return err
					}
				}
			}
			here, _, missing := missingHere(ctx, dirs)
			offers := suggested(dirs, here, missing)
			var steps []installStep
			own, hasOwn := ownUpdate(missing)
			if len(args) == 0 {
				for _, m := range append(append([]inventory.Missing{}, missing...), offers...) {
					if actionable(m) && (!hasOwn || m.Name != own.Name) {
						steps = append(steps, planInstall(m))
					}
				}
			}
			for _, name := range args {
				found := hasOwn && name == own.Name
				for _, m := range append(append([]inventory.Missing{}, missing...), offers...) {
					if m.Name == name && actionable(m) && !found {
						step := planInstall(m)
						step.By = "" // named: not a question any more
						steps, found = append(steps, step), true
					}
				}
				if !found && inventory.Known(name) {
					steps, found = append(steps, planInstall(inventory.Missing{Program: inventory.Program{Name: name}, SameKind: true})), true
				}
				if !found {
					return fmt.Errorf("%s is not something this machine lacks; see: codeagent-sync machines", name)
				}
			}
			sort.SliceStable(steps, func(i, j int) bool { return steps[i].self && !steps[j].self })
			if hasOwn {
				steps = append([]installStep{own}, steps...)
			}

			run := installRun{yes: yes, dryRun: dryRun}
			if err := a.runSteps(ctx, dirs, steps, &run); err != nil || run.restarted {
				return err
			}
			// What was installed may work with something else: the kit with
			// the router. That is offered now, not on the next run.
			if run.done > 0 && len(args) == 0 && a.interactive() {
				here, _, missing := missingHere(ctx, dirs)
				var more []installStep
				for _, m := range suggested(dirs, here, missing) {
					more = append(more, planInstall(m))
				}
				if err := a.runSteps(ctx, dirs, more, &run); err != nil {
					return err
				}
				steps = append(steps, more...)
			}
			if a.jsonOut {
				if steps == nil {
					steps = []installStep{}
				}
				enc := json.NewEncoder(a.out)
				enc.SetIndent("", "  ")
				if err := enc.Encode(map[string]any{"dry_run": !run.asks(a), "install": steps}); err != nil {
					return err
				}
			}
			switch {
			case len(steps) == 0:
				a.success("This machine has everything the others have, in the same or a newer version.")
			case run.done > 0:
				a.info("Run codeagent-sync sync to set up the MCP servers that waited for them.")
			case !run.asks(a) && !dryRun && hasStatus(steps, "available"):
				a.info("To install them: codeagent-sync install --yes; to not be offered one again: codeagent-sync install <name> --skip")
			}
			if run.failed > 0 {
				return exitError{1}
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "install and update without asking")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be installed and updated without changing anything")
	cmd.Flags().BoolVar(&skip, "skip", false, "do not offer the named tools on this machine again")
	return cmd
}

// installRun is how steps are run, and what came of them.
type installRun struct {
	yes, dryRun  bool
	done, failed int
	restarted    bool // the program updated itself and the new version did the rest
}

// asks reports whether steps are run at all: with --yes, or in a terminal.
func (r *installRun) asks(a *app) bool { return !r.dryRun && (r.yes || a.interactive()) }

// runSteps shows, asks about and runs steps. A suggestion is only ever
// asked in a terminal, and once; an install answered with no is not
// offered on this machine again.
func (a *app) runSteps(ctx context.Context, dirs platform.Dirs, steps []installStep, run *installRun) error {
	for i := range steps {
		s := &steps[i]
		what := s.Name
		switch {
		case s.Action == "update":
			what = fmt.Sprintf("%s (%s here, %s%s)", s.Name, s.Here, s.Version, onMachine(s.On))
		case s.By != "":
			what = fmt.Sprintf("%s (works with %s)", s.Name, s.By)
		}
		if s.Status != "available" {
			a.printf("%s!%s %-16s %s\n", colorYellow, colorReset, what, s.Detail)
			continue
		}
		suggestion := s.By != ""
		if !run.asks(a) || (suggestion && !a.interactive()) {
			a.printf("  %-16s %s\n", what, s.Command)
			continue
		}
		verb := "Install"
		if s.Action == "update" {
			verb = "Update"
		}
		ok, err := a.confirm(fmt.Sprintf("%s %s with: %s ?", verb, what, s.Command), true, run.yes && !suggestion)
		if err != nil {
			return err
		}
		choices := loadChoices(dirs.State)
		if suggestion {
			choices.Asked[s.Name] = time.Now()
		}
		if !ok && s.Action == "install" {
			choices.Skip[s.Name] = time.Now()
			s.Status = "skipped"
			a.info("%s is not offered on this machine again; codeagent-sync install %s installs it anyway.", s.Name, s.Name)
		}
		if suggestion || !ok {
			if err := saveChoices(dirs.State, choices); err != nil {
				return err
			}
		}
		if !ok {
			continue
		}
		a.printf("%s→%s %s\n", colorCyan, colorReset, s.Command)
		if s.self {
			code, err := a.updateSelfAndRestart(ctx)
			if err != nil {
				s.Status, s.Detail = "failed", err.Error()
				run.failed++
				a.warn("codeagent-sync was not updated: %v", err)
				continue
			}
			run.restarted = true
			if code != 0 {
				return exitError{code}
			}
			return nil
		}
		// The installer's own output is not part of a JSON result.
		out := a.out
		if a.jsonOut || a.quiet {
			out = a.errOut
		}
		if err := runInstall(ctx, s.argv, a.in, out, a.errOut); err != nil {
			s.Status, s.Detail = "failed", err.Error()
			run.failed++
			a.warn("%s: %s failed: %v", s.Name, s.Action, err)
			continue
		}
		s.Status = "installed"
		run.done++
		if s.Action == "update" {
			a.success("Updated %s.", s.Name)
		} else {
			a.success("Installed %s.", s.Name)
		}
		if p := inventory.Find(ctx, s.Name, dirs.Home); !p.Found {
			s.Detail = "not found on PATH afterwards"
			a.warn("%s is not on PATH yet: open a new terminal, or add its directory to PATH", s.Name)
		}
	}
	if run.done > 0 {
		recordMachine(ctx, dirs, true)
	}
	return nil
}

// offerSuggested asks once, in a terminal, about the tools that work with
// what this machine has; a setup ends with it.
func (a *app) offerSuggested(ctx context.Context, dirs platform.Dirs) error {
	if !a.interactive() {
		return nil
	}
	run := installRun{}
	for round := 0; round < 3; round++ { // the kit, then what works with the kit
		here, _, missing := missingHere(ctx, dirs)
		var steps []installStep
		for _, m := range suggested(dirs, here, missing) {
			steps = append(steps, planInstall(m))
		}
		before := run.done
		if len(steps) == 0 {
			return nil
		}
		if err := a.runSteps(ctx, dirs, steps, &run); err != nil {
			return err
		}
		if run.done == before {
			return nil
		}
	}
	return nil
}

// updateSelfAndRestart replaces this program with the latest release and
// runs the same command line again as the new version.
func (a *app) updateSelfAndRestart(ctx context.Context) (int, error) {
	rel, err := latestRelease()
	if err != nil {
		return 0, fmt.Errorf("check for updates: %w", err)
	}
	if err := selfUpdate(rel); err != nil {
		return 0, err
	}
	a.success("Updated codeagent-sync to %s; continuing as the new version.", rel.TagName)
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	next := exec.CommandContext(ctx, exe, os.Args[1:]...)
	next.Env = append(os.Environ(), reexecEnv+"=1")
	next.Stdin, next.Stdout, next.Stderr = a.in, a.out, a.errOut
	err = next.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func onMachine(name string) string {
	if name == "" {
		return " released"
	}
	return " on " + name
}

func hasStatus(steps []installStep, status string) bool {
	for _, s := range steps {
		if s.Status == status {
			return true
		}
	}
	return false
}

// installHint tells how to get a missing or older program: with install
// when it can run the command, otherwise by hand.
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
	if m.By != "" {
		return fmt.Sprintf("%s works with %s and is not installed here", m.Name, m.By)
	}
	if m.On == "" {
		return fmt.Sprintf("the configuration of %s is synced here but %s is not installed", inventory.Title(m.Name), m.Name)
	}
	return fmt.Sprintf("%s is on %s but not here", m.Name, m.On)
}
