package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sametbrr/codeagent-sync/internal/inventory"
)

// stubInstall records the commands install runs instead of running them.
func stubInstall(t *testing.T, err error) *[][]string {
	t.Helper()
	var ran [][]string
	old := runInstall
	runInstall = func(_ context.Context, argv []string, _ io.Reader, _, _ io.Writer) error {
		ran = append(ran, argv)
		return err
	}
	t.Cleanup(func() { runInstall = old })
	return &ran
}

func TestInstallWhatAnotherMachineHas(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as programs")
	}
	a, b := newSyncedPair(t)
	bin := t.TempDir()
	for _, name := range []string{"codeagent-kit", "codegraph", "curl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a.write(".claude.json", `{"mcpServers": {"codeagent-kit": {"command": "codeagent-kit"}, "codegraph": {"command": "codegraph"}}}`)
	t.Setenv("PATH", bin)
	a.mustRun("machines")
	a.mustRun("sync", "--yes")

	// The second machine has curl only.
	only := t.TempDir()
	if err := os.Symlink(filepath.Join(bin, "curl"), filepath.Join(only, "curl")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", only)
	b.mustRun("sync")
	ran := stubInstall(t, nil)

	var got struct {
		DryRun  bool          `json:"dry_run"`
		Install []installStep `json:"install"`
	}
	if err := json.Unmarshal([]byte(b.mustRun("--json", "install", "--dry-run")), &got); err != nil {
		t.Fatal(err)
	}
	steps := map[string]installStep{}
	for _, s := range got.Install {
		steps[s.Name] = s
	}
	if !got.DryRun || steps["codeagent-kit"].Status != "available" || steps["codegraph"].Status != "manual" || len(*ran) != 0 {
		t.Fatalf("dry run: %+v, ran %v", got, *ran)
	}
	if out := b.mustRun("doctor"); !strings.Contains(out, "codeagent-sync install codeagent-kit") {
		t.Errorf("doctor does not offer the install:\n%s", out)
	}

	// Without a terminal and without --yes nothing is installed.
	if out := b.mustRun("install"); len(*ran) != 0 || !strings.Contains(out, "install --yes") {
		t.Errorf("installed without being asked: %v\n%s", *ran, out)
	}
	out := b.mustRun("install", "--yes")
	if len(*ran) != 1 || (*ran)[0][0] != "sh" || !strings.Contains((*ran)[0][2], "codeagent-kit/main/install.sh") {
		t.Errorf("ran %v\n%s", *ran, out)
	}
	if !strings.Contains(out, "Installed codeagent-kit") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInstallByName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as programs")
	}
	m := newCLIMachine(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	if code, _, errOut := m.run("install", "no-such-program", "--yes"); code == 0 || !strings.Contains(errOut, "not something this machine lacks") {
		t.Errorf("an unknown program: exit %d, %s", code, errOut)
	}
	// A known program can be installed though no other machine has it.
	ran := stubInstall(t, nil)
	m.mustRun("install", "codex", "--yes")
	if len(*ran) != 1 || strings.Join((*ran)[0], " ") != "npm install -g @openai/codex" {
		t.Errorf("ran %v", *ran)
	}
	// Its installer is missing: nothing runs, and that is said.
	*ran = nil
	if out := m.mustRun("install", "codeagent-kit", "--yes"); len(*ran) != 0 || !strings.Contains(out, "curl has to be installed first") {
		t.Errorf("without curl: ran %v\n%s", *ran, out)
	}
	// A failing installer is an error.
	stubInstall(t, errors.New("exit status 1"))
	if code, _, errOut := m.run("install", "codex", "--yes"); code != 1 || !strings.Contains(errOut, "install failed") {
		t.Errorf("a failing installer: exit %d, %s", code, errOut)
	}
}

func TestInstallOffersAntigravityForSyncedConfiguration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as programs")
	}
	_, b := newSyncedPair(t)
	t.Setenv("PATH", t.TempDir())
	b.mustRun("sync", "--yes")
	old, oldApps := installGOOS, inventory.AppPaths
	installGOOS = "linux" // no command there: the download page is given
	inventory.AppPaths = func(string) []string { return nil }
	t.Cleanup(func() { installGOOS, inventory.AppPaths = old, oldApps })

	if out := b.mustRun("install", "--dry-run"); strings.Contains(out, "antigravity") {
		t.Errorf("offered without its configuration:\n%s", out)
	}
	b.write(".gemini/config/mcp_config.json", `{"mcpServers": {}}`)
	if out := b.mustRun("install", "--dry-run"); !strings.Contains(out, "antigravity") || !strings.Contains(out, "antigravity.google/download") {
		t.Errorf("not offered:\n%s", out)
	}
}

func TestInstallUpdatesWhatIsOlderHere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as programs")
	}
	a, b := newSyncedPair(t)
	script := func(dir, name, out string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The first machine has the router, which no MCP server starts, in a
	// newer version, and agy, which the second one lacks.
	newer, older := t.TempDir(), t.TempDir()
	script(newer, "codeagent-router", "codeagent-router 0.4.0")
	script(newer, "agy", "agy 1.5.32")
	script(older, "codeagent-router", "codeagent-router 0.3.0")
	script(older, "curl", "")
	t.Setenv("PATH", newer)
	a.mustRun("machines") // records the machine again, with this PATH
	a.mustRun("sync", "--yes")

	t.Setenv("PATH", older)
	b.mustRun("machines")
	b.mustRun("sync", "--yes")
	if out := b.mustRun("sync"); !strings.Contains(out, "2 to install or update here") || !strings.Contains(out, "codeagent-router") {
		t.Errorf("the sync does not say what is behind:\n%s", out)
	}
	old := installGOOS
	installGOOS = "linux" // agy has no command there
	t.Cleanup(func() { installGOOS = old })
	var got struct {
		Install []installStep `json:"install"`
	}
	if err := json.Unmarshal([]byte(b.mustRun("--json", "install", "--dry-run")), &got); err != nil {
		t.Fatal(err)
	}
	steps := map[string]installStep{}
	for _, s := range got.Install {
		steps[s.Name] = s
	}
	if r := steps["codeagent-router"]; r.Action != "update" || r.Here != "0.3.0" || r.Version != "0.4.0" || r.Status != "available" {
		t.Errorf("the router: %+v", r)
	}
	if g := steps["agy"]; g.Action != "install" || g.Status != "manual" {
		t.Errorf("agy: %+v", g)
	}
	if out := b.mustRun("doctor"); !strings.Contains(out, "codeagent-router is older here (0.3.0, 0.4.0 on") {
		t.Errorf("doctor:\n%s", out)
	}
	ran := stubInstall(t, nil)
	if out := b.mustRun("install", "--yes"); len(*ran) != 1 || !strings.Contains((*ran)[0][2], "codeagent-router/main/install.sh") || !strings.Contains(out, "Updated codeagent-router") {
		t.Errorf("ran %v\n%s", *ran, out)
	}
	// The newer machine is not asked to go back.
	t.Setenv("PATH", newer)
	a.mustRun("sync")
	a.mustRun("sync")
	if out := a.mustRun("install", "--dry-run"); strings.Contains(out, "codeagent-router") {
		t.Errorf("the newer machine:\n%s", out)
	}
}

func TestInstallUpdatesItselfFirst(t *testing.T) {
	m := newCLIMachine(t)
	t.Setenv("PATH", t.TempDir())
	oldVersion, oldRelease := version, latestRelease
	version = "0.4.0"
	latestRelease = func() (*GitHubRelease, error) { return &GitHubRelease{TagName: "v0.5.0"}, nil }
	t.Cleanup(func() { version, latestRelease = oldVersion, oldRelease })

	var got struct {
		Install []installStep `json:"install"`
	}
	if err := json.Unmarshal([]byte(m.mustRun("--json", "install", "codex", "--dry-run")), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Install) != 2 || got.Install[0].Name != "codeagent-sync" || got.Install[0].Action != "update" || got.Install[0].Version != "0.5.0" {
		t.Errorf("its own update is not first: %+v", got.Install)
	}
	// The run that follows the update does not update again.
	t.Setenv(reexecEnv, "1")
	if out := m.mustRun("install", "--dry-run"); strings.Contains(out, "codeagent-sync") {
		t.Errorf("after the update:\n%s", out)
	}
	t.Setenv(reexecEnv, "")
	latestRelease = func() (*GitHubRelease, error) { return &GitHubRelease{TagName: "v0.4.0"}, nil }
	if out := m.mustRun("install", "--dry-run"); strings.Contains(out, "codeagent-sync") {
		t.Errorf("already the latest:\n%s", out)
	}
}
