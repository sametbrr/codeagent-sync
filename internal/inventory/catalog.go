package inventory

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// CatalogFile is the user's own tools, in the state directory; it syncs.
const CatalogFile = "tools.yaml"

//go:embed catalog.yaml
var builtinCatalog []byte

// Tool is a provider, a CodeAgent tool or another tool that every machine
// records: whether it is installed, how, and in which version.
type Tool struct {
	Name     string              `yaml:"name" json:"name"`
	Title    string              `yaml:"title,omitempty" json:"title,omitempty"`
	Kind     string              `yaml:"kind,omitempty" json:"kind,omitempty"`
	Commands []string            `yaml:"commands,omitempty" json:"commands,omitempty"`
	Apps     map[string][]string `yaml:"apps,omitempty" json:"apps,omitempty"`
	Install  map[string]string   `yaml:"install,omitempty" json:"install,omitempty"`
	Upgrade  map[string]string   `yaml:"upgrade,omitempty" json:"upgrade,omitempty"`
	Manual   string              `yaml:"manual,omitempty" json:"manual,omitempty"`
	Suggests []string            `yaml:"suggests,omitempty" json:"suggests,omitempty"`
	Own      bool                `yaml:"-" json:"own,omitempty"` // from the user's file
}

// catalog is the tools in use: the built-in ones, then the user's.
var catalog = mustParse(builtinCatalog)

func mustParse(data []byte) []Tool {
	tools, err := parseCatalog(data)
	if err != nil {
		panic("built-in catalog: " + err.Error())
	}
	return tools
}

func parseCatalog(data []byte) ([]Tool, error) {
	var doc struct {
		Tools []Tool `yaml:"tools"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	for _, t := range doc.Tools {
		if !plainName.MatchString(t.Name) {
			return nil, fmt.Errorf("%q is not a tool name (lower-case letters, digits, . _ -)", t.Name)
		}
	}
	return doc.Tools, nil
}

// LoadCatalog sets the tools in use to the built-in ones and those of the
// user's file in the state directory; one with a built-in tool's name
// replaces it. With a file that cannot be read the built-in tools are used
// and the error is returned.
func LoadCatalog(stateDir string) error {
	catalog = mustParse(builtinCatalog)
	data, err := os.ReadFile(filepath.Join(stateDir, CatalogFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	own, err := parseCatalog(data)
	if err != nil {
		return fmt.Errorf("%s: %w", CatalogFile, err)
	}
	for _, t := range own {
		t.Own = true
		replaced := false
		for i := range catalog {
			if catalog[i].Name == t.Name {
				catalog[i], replaced = t, true
			}
		}
		if !replaced {
			catalog = append(catalog, t)
		}
	}
	return nil
}

// Catalog returns the tools in use.
func Catalog() []Tool { return append([]Tool{}, catalog...) }

func lookup(name string) (Tool, bool) {
	for _, t := range catalog {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// perSystem picks a system's entry, or the one for every system.
func perSystem(m map[string]string, goos string) string {
	if text, ok := m[goos]; ok {
		return text
	}
	return m["any"]
}

func installText(name, goos string) string {
	t, _ := lookup(name)
	return perSystem(t.Install, goos)
}

// Manual returns the page a tool is downloaded from, when it is known.
func Manual(name string) string {
	t, _ := lookup(name)
	return t.Manual
}

// Title is the name a tool is called by, its own name when it has no other.
func Title(name string) string {
	if t, ok := lookup(name); ok && t.Title != "" {
		return t.Title
	}
	return name
}

// Known reports whether a name is a tool of the catalog.
func Known(name string) bool {
	_, ok := lookup(name)
	return ok
}

// Suggested lists the tools that work with a tool this machine has and
// that it lacks, each with the tool that suggests it.
func Suggested(here Machine) map[string]string {
	found := map[string]bool{}
	for _, p := range here.Tools {
		found[p.Name] = p.Found
	}
	out := map[string]string{}
	for _, t := range catalog {
		for _, s := range t.Suggests {
			if found[t.Name] && !found[s] && Known(s) {
				out[s] = t.Name
			}
		}
	}
	return out
}

// appPaths expands a tool's application paths for this system.
func appPaths(t Tool, goos, home string) []string {
	var out []string
	for _, p := range t.Apps[goos] {
		if strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, p[2:])
		}
		missing := false
		p = os.Expand(p, func(name string) string {
			v := os.Getenv(name)
			missing = missing || v == ""
			return v
		})
		if !missing {
			out = append(out, filepath.FromSlash(p))
		}
	}
	return out
}
