package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T3 Code's preferences travel; what belongs to one machine (project
// scripts, how the providers are set up, devices) and the files that are not
// preferences at all stay where they are.
func TestT3CodePreferences(t *testing.T) {
	a, b := newSyncedPair(t)
	const dir = ".t3/userdata/"

	a.write(dir+"settings.json", `{
  "defaultRuntimeMode": "full",
  "projectScriptOverrides": {"project-on-a": [{"name": "build"}]},
  "projectSettingsOverrides": {"project-on-a": {"defaultProjectScripts": []}},
  "providerInstances": {"custom": {"apiKey": "KEY-OF-A"}},
  "providerDisplayNamesMigrated": true
}
`)
	a.write(dir+"client-settings.json", `{"fontSizeCode": 14, "voiceMicrophone": "microphone-of-a", "browserProfiles": [{"id": "profile-of-a"}]}`+"\n")
	a.write(dir+"keybindings.json", `[{"key": "mod+k", "command": "thread.new"}]`+"\n")
	a.write(dir+"themes/mine.json", `{"name": "mine"}`+"\n")
	a.write(dir+"desktop-settings.json", `{"window": "of a"}`)
	a.write(dir+"secrets/token", "TOKEN-OF-A")
	a.write(dir+"server-runtime.json", `{"port": 1}`)

	b.write(dir+"settings.json", `{
  "defaultRuntimeMode": "safe",
  "projectScriptOverrides": {"project-on-b": [{"name": "test"}]},
  "providerInstances": {"other": {"apiKey": "KEY-OF-B"}}
}
`)
	b.write(dir+"client-settings.json", `{"fontSizeCode": 12, "voiceMicrophone": "microphone-of-b"}`+"\n")

	if out := a.mustRun("sync"); !strings.Contains(out, "t3code/settings.json") || strings.Contains(out, "secrets") {
		t.Fatalf("sync on a:\n%s", out)
	}
	b.mustRun("sync")

	settings := b.read(dir + "settings.json")
	for _, want := range []string{`"full"`, "project-on-b", "KEY-OF-B"} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings.json on b lacks %s:\n%s", want, settings)
		}
	}
	for _, not := range []string{"project-on-a", "KEY-OF-A", "custom", "providerDisplayNamesMigrated", "projectSettingsOverrides"} {
		if strings.Contains(settings, not) {
			t.Errorf("settings.json on b has %s of a:\n%s", not, settings)
		}
	}
	client := b.read(dir + "client-settings.json")
	if !strings.Contains(client, "14") || !strings.Contains(client, "microphone-of-b") || strings.Contains(client, "of-a") {
		t.Errorf("client-settings.json on b:\n%s", client)
	}
	if got := b.read(dir + "keybindings.json"); !strings.Contains(got, "thread.new") {
		t.Errorf("keybindings.json on b: %s", got)
	}
	if got := b.read(dir + "themes/mine.json"); !strings.Contains(got, "mine") {
		t.Errorf("the theme on b: %s", got)
	}
	for _, rel := range []string{"desktop-settings.json", "secrets/token", "server-runtime.json"} {
		if _, err := os.Stat(filepath.Join(b.home, filepath.FromSlash(dir+rel))); err == nil {
			t.Errorf("%s went to b", rel)
		}
	}

	// A change to what stays here is not a change to sync; a preference is.
	a.write(dir+"settings.json", strings.Replace(a.read(dir+"settings.json"), "project-on-a", "renamed-on-a", 1))
	if out := a.mustRun("sync"); strings.Contains(out, "t3code") {
		t.Errorf("a machine-only change was sent:\n%s", out)
	}
	b.write(dir+"client-settings.json", strings.Replace(b.read(dir+"client-settings.json"), "14", "16", 1))
	b.mustRun("sync")
	a.mustRun("sync")
	client = a.read(dir + "client-settings.json")
	if !strings.Contains(client, "16") || !strings.Contains(client, "microphone-of-a") || !strings.Contains(client, "profile-of-a") {
		t.Errorf("client-settings.json on a:\n%s", client)
	}
	if got := a.read(dir + "settings.json"); !strings.Contains(got, "renamed-on-a") || !strings.Contains(got, "KEY-OF-A") {
		t.Errorf("settings.json on a lost what is its own:\n%s", got)
	}
}
