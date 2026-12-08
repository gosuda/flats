package plugins_test

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/clientstate"
	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/plugins"
)

func TestBootstrapReleaseContract(t *testing.T) {
	revision, err := clientstate.SkillRevision(plugins.Skill)
	if err != nil {
		t.Fatal(err)
	}
	if revision != clientstate.BootstrapRevision {
		t.Fatalf("skill revision %d != server revision %d", revision, clientstate.BootstrapRevision)
	}
	// Every bootstrap behavior revision is paired with an explicit plugin release.
	versions := map[int]string{1: "0.3.0", 2: "0.4.0", 3: "0.5.0", 4: "0.6.0"}
	want, ok := versions[revision]
	if !ok {
		t.Fatal("add the plugin release paired with the new bootstrap revision")
	}
	for _, path := range []string{"flats/.claude-plugin/plugin.json", "flats/.codex-plugin/plugin.json", "flats/.cursor-plugin/plugin.json", "flats/.antigravity-plugin/plugin.json"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var plugin struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(b, &plugin); err != nil {
			t.Fatal(err)
		}
		if plugin.Version != want {
			t.Errorf("%s version=%s, bootstrap %d requires %s", path, plugin.Version, revision, want)
		}
	}
}

func TestMarketplaceReleaseContract(t *testing.T) {
	// Claude pins the plugin release; Cursor versions the marketplace metadata.
	for _, tc := range []struct {
		name, path string
		metadata   bool
	}{
		{name: "Claude", path: "../.claude-plugin/marketplace.json"},
		{name: "Cursor", path: "../.cursor-plugin/marketplace.json", metadata: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			var catalog struct {
				Metadata struct {
					Version string `json:"version"`
				} `json:"metadata"`
				Plugins []struct{ Name, Version string } `json:"plugins"`
			}
			if err := json.Unmarshal(b, &catalog); err != nil {
				t.Fatal(err)
			}
			b, err = os.ReadFile("flats/.codex-plugin/plugin.json")
			if err != nil {
				t.Fatal(err)
			}
			var plugin struct {
				Version string `json:"version"`
			}
			if err := json.Unmarshal(b, &plugin); err != nil {
				t.Fatal(err)
			}
			version := catalog.Metadata.Version
			if !tc.metadata {
				version = ""
				for _, p := range catalog.Plugins {
					if p.Name == "flats" {
						version = p.Version
					}
				}
			}
			if version != plugin.Version {
				t.Fatalf("catalog release %q != plugin release %q", version, plugin.Version)
			}
		})
	}
	// The Codex catalog has no version field; its local source must select the
	// same versioned plugin directory rather than a stale alternate copy.
	b, err := os.ReadFile("../.agents/plugins/marketplace.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Plugins []struct {
			Name   string                        `json:"name"`
			Source struct{ Source, Path string } `json:"source"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(b, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, plugin := range catalog.Plugins {
		if plugin.Name == "flats" {
			if plugin.Source.Source != "local" || plugin.Source.Path != "./plugins/flats" {
				t.Fatalf("unexpected Codex source: %+v", plugin.Source)
			}
			return
		}
	}
	t.Fatal("Codex catalog lacks Flats")
}

func TestPluginSkillBoundary(t *testing.T) {
	ostest.SkipOnWindows(t, "a checkout has no symlinks without Developer Mode")
	// Development skills live in .agents/skills and ship with the checkout only;
	// the plugin carries integration skills for agents that use a Flats host.
	dev, err := os.ReadDir("../.agents/skills")
	if err != nil {
		t.Fatal(err)
	}
	devNames := map[string]bool{}
	for _, e := range dev {
		devNames[e.Name()] = true
		for _, link := range []string{"../.claude/skills/", "../.cursor/skills/"} {
			target, err := os.Readlink(link + e.Name())
			if err != nil || target != "../../.agents/skills/"+e.Name() {
				t.Errorf("%s%s must be a symlink to ../../.agents/skills/%s (target %q, err %v)", link, e.Name(), e.Name(), target, err)
			}
		}
	}
	shipped, err := os.ReadDir("flats/skills")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range shipped {
		if devNames[e.Name()] {
			t.Errorf("skill %q is both a development skill and shipped in the plugin", e.Name())
		}
	}
	// Every catalog entry must resolve inside plugins/, never to .agents/skills.
	for _, path := range []string{"../.claude-plugin/marketplace.json", "../.cursor-plugin/marketplace.json", "../.agents/plugins/marketplace.json"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var catalog struct {
			Plugins []struct {
				Source json.RawMessage `json:"source"`
			} `json:"plugins"`
		}
		if err := json.Unmarshal(b, &catalog); err != nil {
			t.Fatal(err)
		}
		for _, p := range catalog.Plugins {
			if s := string(p.Source); strings.Contains(s, "skills") || strings.Contains(s, ".agents/skills") {
				t.Errorf("%s: plugin source %s must not point at skill directories", path, s)
			}
		}
	}
}

// TestAntigravityPluginContract guards the offline contract of the Antigravity
// plugin manifest and MCP config against regressions in CI where `agy` is
// unavailable. `agy plugin validate` remains the authoritative loader check.
func TestAntigravityPluginContract(t *testing.T) {
	raw, err := os.ReadFile("flats/.antigravity-plugin/plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	// Allowed keys from https://antigravity.google/schemas/v1/plugin.json (checked 2026-12-01).
	allowed := map[string]bool{
		"$schema": true, "name": true, "displayName": true, "display_name": true,
		"description": true, "version": true, "disabled": true, "logo": true,
		"suggestedPrompts": true, "suggested_prompts": true, "skills": true,
		"author": true, "homepage": true, "repository": true, "license": true,
		"keywords": true, "extensions": true, "source": true, "sourcePath": true,
		"source_path": true,
	}
	deprecated := map[string]bool{"source": true, "sourcePath": true, "source_path": true}
	for k := range fields {
		if !allowed[k] {
			t.Errorf("unknown Antigravity manifest key %q", k)
		}
		if deprecated[k] {
			t.Errorf("deprecated Antigravity manifest key %q must not be set", k)
		}
	}

	var manifest struct {
		Name             string          `json:"name"`
		DisplayName      string          `json:"displayName"`
		Description      string          `json:"description"`
		SuggestedPrompts []string        `json:"suggestedPrompts"`
		Skills           json.RawMessage `json:"skills"`
		Author           struct {
			Name string `json:"name"`
		} `json:"author"`
		License  string   `json:"license"`
		Keywords []string `json:"keywords"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	kebab := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	if manifest.Name != "flats" || !kebab.MatchString(manifest.Name) {
		t.Errorf("name = %q, want kebab-case %q", manifest.Name, "flats")
	}
	if strings.TrimSpace(manifest.DisplayName) == "" {
		t.Error("displayName is empty")
	}
	if strings.TrimSpace(manifest.Description) == "" {
		t.Error("description is empty")
	}
	if len(manifest.SuggestedPrompts) < 1 || len(manifest.SuggestedPrompts) > 3 {
		t.Errorf("suggestedPrompts count = %d, want 1..3", len(manifest.SuggestedPrompts))
	}
	for i, prompt := range manifest.SuggestedPrompts {
		if strings.TrimSpace(prompt) == "" {
			t.Errorf("suggestedPrompts[%d] is blank", i)
		}
	}
	if len(manifest.Skills) > 0 && string(manifest.Skills) != "null" {
		var single string
		var list []string
		if err := json.Unmarshal(manifest.Skills, &single); err == nil {
			list = []string{single}
		} else if err := json.Unmarshal(manifest.Skills, &list); err != nil {
			t.Fatalf("skills must be a string or string array: %s", manifest.Skills)
		}
		for _, dir := range list {
			clean := path.Clean(dir)
			if strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
				t.Errorf("skills path %q escapes plugins/flats/", dir)
			}
		}
	}

	// Keep metadata and starter prompts aligned with the Codex manifest.
	codexRaw, err := os.ReadFile("flats/.codex-plugin/plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var codex struct {
		Description string `json:"description"`
		Author      struct {
			Name string `json:"name"`
		} `json:"author"`
		License   string   `json:"license"`
		Keywords  []string `json:"keywords"`
		Interface struct {
			DefaultPrompt []string `json:"defaultPrompt"`
		} `json:"interface"`
	}
	if err := json.Unmarshal(codexRaw, &codex); err != nil {
		t.Fatal(err)
	}
	if manifest.Description != codex.Description {
		t.Errorf("description = %q, want %q", manifest.Description, codex.Description)
	}
	if manifest.Author.Name != codex.Author.Name {
		t.Errorf("author.name = %q, want %q", manifest.Author.Name, codex.Author.Name)
	}
	if manifest.License != codex.License {
		t.Errorf("license = %q, want %q", manifest.License, codex.License)
	}
	if !slices.Equal(manifest.Keywords, codex.Keywords) {
		t.Errorf("keywords = %v, want %v", manifest.Keywords, codex.Keywords)
	}
	if !slices.Equal(manifest.SuggestedPrompts, codex.Interface.DefaultPrompt) {
		t.Errorf("suggestedPrompts = %v, want %v", manifest.SuggestedPrompts, codex.Interface.DefaultPrompt)
	}

	// Antigravity's mcp_config.json must declare the same flats server as .mcp.json.
	type mcpFile struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	readMCP := func(p string) mcpFile {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var m mcpFile
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		return m
	}
	agyMCP := readMCP("flats/mcp_config.json")
	sharedMCP := readMCP("flats/.mcp.json")
	if len(agyMCP.MCPServers) != len(sharedMCP.MCPServers) {
		t.Fatalf("mcp_config.json has %d servers, .mcp.json has %d", len(agyMCP.MCPServers), len(sharedMCP.MCPServers))
	}
	got, ok := agyMCP.MCPServers["flats"]
	want, okShared := sharedMCP.MCPServers["flats"]
	if !ok || !okShared || got.Command != want.Command || !slices.Equal(got.Args, want.Args) {
		t.Fatalf("mcp_config.json flats server = %+v, .mcp.json = %+v", got, want)
	}
}
