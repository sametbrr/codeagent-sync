package main

import (
	"strings"
	"testing"
	"time"
)

// stubReleases makes this program version here, with latest released.
func stubReleases(t *testing.T, here, latest string) (checks, installs *int) {
	t.Helper()
	oldVersion, oldRelease, oldChanges, oldApply := version, latestRelease, fetchChanges, applyUpdate
	checks, installs = new(int), new(int)
	version = here
	latestRelease = func() (*GitHubRelease, error) {
		*checks++
		return &GitHubRelease{TagName: "v" + latest}, nil
	}
	fetchChanges = func(from, to string) []string { return []string{"Add install", "Record every provider"} }
	applyUpdate = func(*GitHubRelease) error {
		*installs++
		return nil
	}
	t.Cleanup(func() {
		version, latestRelease, fetchChanges, applyUpdate = oldVersion, oldRelease, oldChanges, oldApply
	})
	return checks, installs
}

func TestUpdateCheckIsRemembered(t *testing.T) {
	dir := t.TempDir()
	checks, installs := stubReleases(t, "0.4.0", "0.5.0")
	now := time.Now()

	items := updateNotice(dir, now)
	if len(items) != 1 || items[0].ID != "update:0.5.0" || !strings.Contains(items[0].Text, "Add install; Record every provider") {
		t.Fatalf("notify: %+v", items)
	}
	if !strings.Contains(items[0].Text, "Ask the user whether to update") {
		t.Errorf("the agent is not told to ask: %s", items[0].Text)
	}
	// Soon after, the answer is remembered; nothing is ever installed here.
	if items = updateNotice(dir, now.Add(time.Hour)); len(items) != 1 || *checks != 1 || *installs != 0 {
		t.Errorf("an hour later: %+v, %d checks, %d installs", items, *checks, *installs)
	}
	if updateNotice(dir, now.Add(7*time.Hour)); *checks != 2 {
		t.Errorf("seven hours later: %d checks", *checks)
	}

	// Off: nothing is asked or told.
	s := loadUpdateState(dir)
	s.Mode = updateOff
	if err := saveUpdateState(dir, s); err != nil {
		t.Fatal(err)
	}
	if items = updateNotice(dir, now.Add(48*time.Hour)); len(items) != 0 || *checks != 2 {
		t.Errorf("off: %+v, %d checks", items, *checks)
	}
}

func TestUpdateCheckNeedsARelease(t *testing.T) {
	dir := t.TempDir()
	checks, _ := stubReleases(t, "dev", "0.5.0")
	if items := updateNotice(dir, time.Now()); len(items) != 0 || *checks != 0 {
		t.Errorf("a development build: %+v, %d checks", items, *checks)
	}
	version = "0.5.0"
	if items := updateNotice(dir, time.Now()); len(items) != 0 || *checks != 1 {
		t.Errorf("the latest release: %+v, %d checks", items, *checks)
	}
	version = "0.4.0"
	t.Setenv(noUpdateEnv, "1")
	if items := updateNotice(t.TempDir(), time.Now()); len(items) != 0 || *checks != 1 {
		t.Errorf("checking switched off by the environment: %+v, %d checks", items, *checks)
	}
}

func TestUpdateCommand(t *testing.T) {
	m := newCLIMachine(t)
	_, installs := stubReleases(t, "0.4.0", "0.5.0")

	if out := m.mustRun("update", "--check"); !strings.Contains(out, "v0.5.0 is available") || !strings.Contains(out, "Record every provider") || *installs != 0 {
		t.Errorf("--check:\n%s", out)
	}
	if out := m.mustRun("update"); !strings.Contains(out, "Updated to v0.5.0") || !strings.Contains(out, "Add install") || *installs != 1 {
		t.Errorf("update:\n%s", out)
	}
	if code, _, errOut := m.run("update", "--notify", "always"); code == 0 || !strings.Contains(errOut, "on or off") {
		t.Errorf("a wrong choice: exit %d, %s", code, errOut)
	}
	// Run by hand, update installs at once; nothing else does.
	if _, out, _ := m.run("doctor"); !strings.Contains(out, "v0.5.0 is available") || !strings.Contains(out, "asks before updating") || !strings.Contains(out, "updated from v0.4.0 to v0.5.0") || *installs != 1 {
		t.Errorf("doctor (%d installs):\n%s", *installs, out)
	}
	m.mustRun("update", "--notify", "off")
	if _, out, _ := m.run("doctor"); strings.Contains(out, "is available") || !strings.Contains(out, "does not check") {
		t.Errorf("doctor with the checks off:\n%s", out)
	}
}

func TestSummarizeChanges(t *testing.T) {
	got := summarizeChanges([]string{"Add install\n\nbody", "build(deps): bump x (#12)", "ci: publish", "Fix the hint", ""})
	if strings.Join(got, "|") != "Add install|Fix the hint" {
		t.Errorf("%v", got)
	}
	var many []string
	for i := 0; i < maxChanges+3; i++ {
		many = append(many, "change")
	}
	if got = summarizeChanges(many); len(got) != maxChanges+1 || got[maxChanges] != "and 3 earlier changes" {
		t.Errorf("%v", got)
	}
}
