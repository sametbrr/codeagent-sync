package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sametbrr/codeagent-sync/internal/util"
)

// The program checks for a newer release of itself a few times a day, in
// the background syncs and after a sync run by hand, and tells about one
// with what changed. It never installs a release by itself: the user agrees
// first, or runs codeagent-sync update, which updates at once.
const (
	updateFile       = "update.json"
	updateCheckEvery = 6 * time.Hour
	noUpdateEnv      = "CODEAGENT_SYNC_NO_UPDATE_CHECK"

	updateNotify = "notify" // tell about a newer release (the default)
	updateOff    = "off"    // do not check
)

// updateState is what this machine knows about releases.
type updateState struct {
	Mode    string      `json:"mode,omitempty"`
	Checked time.Time   `json:"checked,omitempty"`
	Latest  string      `json:"latest,omitempty"`  // the newest release seen
	Since   string      `json:"since,omitempty"`   // the version Changes start from
	Changes []string    `json:"changes,omitempty"` // what changed from Since to Latest
	Updated *updateDone `json:"updated,omitempty"` // the last update installed here
}

type updateDone struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	At      time.Time `json:"at"`
	Changes []string  `json:"changes,omitempty"`
}

func (s updateState) mode() string {
	if s.Mode == updateOff {
		return updateOff
	}
	return updateNotify
}

// available reports whether a release newer than this program is known.
func (s updateState) available() bool {
	return releaseVersion.MatchString(version) && s.Latest != "" &&
		util.CompareVersions(s.Latest, strings.TrimPrefix(version, "v")) > 0
}

func loadUpdateState(stateDir string) updateState {
	var s updateState
	if data, err := os.ReadFile(filepath.Join(stateDir, updateFile)); err == nil {
		_ = json.Unmarshal(data, &s) // a damaged file only means checking again
	}
	return s
}

func saveUpdateState(stateDir string, s updateState) error {
	return saveJSON(filepath.Join(stateDir, updateFile), s)
}

// Replaced by tests.
var (
	applyUpdate  = selfUpdate
	fetchChanges = releaseChanges
)

// updateOut is where the updater reports its own steps.
var updateOut io.Writer = os.Stdout

// checkUpdate asks for the latest release when the last answer is older
// than updateCheckEvery (or force), and remembers it with what changed
// since this version. It does nothing for a build that is not a release,
// when checking is off, and when noUpdateEnv is set. A failed check counts
// as a check: the next one is due after the same wait.
func checkUpdate(stateDir string, now time.Time, force bool) updateState {
	s := loadUpdateState(stateDir)
	if !releaseVersion.MatchString(version) || os.Getenv(noUpdateEnv) != "" {
		return s
	}
	if !force && (s.mode() == updateOff || now.Sub(s.Checked) < updateCheckEvery) {
		return s
	}
	s.Checked = now
	here := strings.TrimPrefix(version, "v")
	if rel, err := latestRelease(); err == nil {
		latest := strings.TrimPrefix(rel.TagName, "v")
		if latest != s.Latest || here != s.Since {
			s.Latest, s.Since, s.Changes = latest, here, nil
			if util.CompareVersions(latest, here) > 0 {
				s.Changes = fetchChanges(here, latest)
			}
		}
	}
	_ = saveUpdateState(stateDir, s)
	return s
}

// updateNotice is what to tell the user about a newer release, for the
// agent to pass on. Nothing is installed: the agent asks first.
func updateNotice(stateDir string, now time.Time) []noticeItem {
	s := checkUpdate(stateDir, now, false)
	if !s.available() || s.mode() == updateOff {
		return nil
	}
	return []noticeItem{{ID: "update:" + s.Latest,
		Text: fmt.Sprintf("codeagent-sync v%s is available (this machine runs v%s).%s Ask the user whether to update now; if they agree, run: codeagent-sync update",
			s.Latest, strings.TrimPrefix(version, "v"), changesText(s.Changes))}}
}

// installUpdate installs a release and records it, for doctor.
func installUpdate(stateDir string, rel *GitHubRelease, changes []string) error {
	if err := applyUpdate(rel); err != nil {
		return err
	}
	s := loadUpdateState(stateDir)
	s.Updated = &updateDone{From: strings.TrimPrefix(version, "v"), To: strings.TrimPrefix(rel.TagName, "v"), At: time.Now(), Changes: changes}
	_ = saveUpdateState(stateDir, s)
	return nil
}

func changesText(changes []string) string {
	if len(changes) == 0 {
		return ""
	}
	return " What changed: " + strings.Join(changes, "; ") + "."
}

// maxChanges is how many changes are told about.
const maxChanges = 8

// releaseChanges lists what changed between two releases: the first line
// of each commit, newest last, without dependency and CI housekeeping.
func releaseChanges(from, to string) []string {
	req, err := http.NewRequest("GET", "https://api.github.com/repos/sametbrr/codeagent-sync/compare/v"+from+"...v"+to, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "codeagent-sync/"+version)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	var doc struct {
		Commits []struct {
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commits"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&doc) != nil {
		return nil
	}
	var subjects []string
	for _, c := range doc.Commits {
		subjects = append(subjects, c.Commit.Message)
	}
	return summarizeChanges(subjects)
}

func summarizeChanges(messages []string) []string {
	var out []string
	for _, m := range messages {
		subject, _, _ := strings.Cut(strings.TrimSpace(m), "\n")
		lower := strings.ToLower(subject)
		if subject == "" || strings.HasPrefix(lower, "build(deps") || strings.HasPrefix(lower, "ci:") || strings.HasPrefix(lower, "ci(") || strings.HasPrefix(lower, "merge ") {
			continue
		}
		out = append(out, subject)
	}
	if len(out) > maxChanges {
		rest := len(out) - maxChanges
		out = append(out[len(out)-maxChanges:], fmt.Sprintf("and %d earlier changes", rest))
	}
	return out
}

// reportUpdate says after a command run by hand that a newer release
// exists, checking for one when the last check is old. In a terminal it
// asks whether to update now; elsewhere it only says how.
func (a *app) reportUpdate(stateDir string) {
	s := checkUpdate(stateDir, time.Now(), false)
	if !s.available() || s.mode() == updateOff {
		return
	}
	a.printf("%s↑%s codeagent-sync v%s is available (this is v%s)\n", colorCyan, colorReset, s.Latest, strings.TrimPrefix(version, "v"))
	a.printChanges(s.Changes)
	if a.quiet || a.jsonOut || !a.interactive() {
		a.info("Update with: codeagent-sync update")
		return
	}
	if ok, err := a.confirm("Update now?", true, false); err != nil || !ok {
		return
	}
	rel, err := latestRelease()
	if err == nil {
		err = installUpdate(stateDir, rel, s.Changes)
	}
	if err != nil {
		a.warn("codeagent-sync was not updated: %v", err)
		return
	}
	a.success("Updated to %s.", rel.TagName)
}

func (a *app) printChanges(changes []string) {
	for _, c := range changes {
		a.printf("    %s%s%s\n", colorDim, c, colorReset)
	}
}

// updateFindings reports for doctor this program's version and how it is
// kept up to date.
func updateFindings(stateDir string) []finding {
	here := strings.TrimPrefix(version, "v")
	if !releaseVersion.MatchString(version) {
		return []finding{{"version", "ok", here + " (not a release; updates are not checked)"}}
	}
	s := checkUpdate(stateDir, time.Now(), false)
	how := "tells about new releases and asks before updating"
	if s.mode() == updateOff {
		how = "does not check for new releases; turn it on with codeagent-sync update --notify on"
	}
	out := []finding{{"version", "ok", "v" + here + "; " + how}}
	if s.available() && s.mode() != updateOff {
		out[0] = finding{"version", "warn", fmt.Sprintf("v%s is available (this is v%s): codeagent-sync update", s.Latest, here)}
		out = append(out, finding{"version", "ok", how})
	}
	if u := s.Updated; u != nil {
		out = append(out, finding{"version", "ok", fmt.Sprintf("updated from v%s to v%s, %s ago", u.From, u.To, ago(time.Since(u.At)))})
	}
	return out
}
