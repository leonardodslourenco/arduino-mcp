package mcpserver

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPluginManifestBundle(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "plugins", "arduino-mcp")

	// 1. Validate plugin.json strictly.
	manifestBytes, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		t.Fatalf("read plugin.json: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(manifestBytes, &raw); err != nil {
		t.Fatalf("parse plugin.json: %v", err)
	}
	allowedKeys := map[string]bool{
		"name":             true,
		"displayName":      true,
		"description":      true,
		"version":          true,
		"author":           true,
		"homepage":         true,
		"repository":       true,
		"logo":             true,
		"suggestedPrompts": true,
	}
	for k := range raw {
		if !allowedKeys[k] {
			t.Errorf("plugin.json contains disallowed top-level key %q", k)
		}
	}
	kebabRe := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	for _, reqKey := range []string{"name", "displayName", "description", "version", "homepage", "repository", "logo"} {
		val, ok := raw[reqKey].(string)
		if !ok || strings.TrimSpace(val) == "" {
			t.Errorf("plugin.json field %q must be a non-empty string", reqKey)
		}
	}
	if name, _ := raw["name"].(string); !kebabRe.MatchString(name) {
		t.Errorf("plugin.json name %q must be kebab-case", name)
	} else if name != "arduino-mcp" {
		t.Errorf("plugin.json name = %q, want arduino-mcp", name)
	}
	if ver, _ := raw["version"].(string); ver != defaultVersion {
		t.Errorf("plugin.json version = %q, want defaultVersion %q", ver, defaultVersion)
	}
	author, ok := raw["author"].(map[string]any)
	if !ok {
		t.Errorf("plugin.json author must be an object")
	} else if an, _ := author["name"].(string); strings.TrimSpace(an) == "" {
		t.Errorf("plugin.json author.name must be non-empty")
	}
	promptsRaw, ok := raw["suggestedPrompts"].([]any)
	if !ok || len(promptsRaw) < 1 || len(promptsRaw) > 3 {
		t.Errorf("plugin.json suggestedPrompts must have 1..3 items, got %v", raw["suggestedPrompts"])
	} else {
		for i, p := range promptsRaw {
			ps, ok := p.(string)
			if !ok || strings.TrimSpace(ps) == "" {
				t.Errorf("suggestedPrompts[%d] must be a non-empty string", i)
			}
		}
	}

	logoRel, _ := raw["logo"].(string)
	if filepath.IsAbs(logoRel) || strings.Contains(logoRel, "..") {
		t.Errorf("plugin.json logo %q must be a safe relative path", logoRel)
	}
	ext := strings.ToLower(filepath.Ext(logoRel))
	validExts := map[string]bool{".svg": true, ".png": true, ".jpg": true, ".jpeg": true, ".webp": true}
	if !validExts[ext] {
		t.Errorf("plugin.json logo extension %q is not supported", ext)
	}
	logoPath := filepath.Join(pluginDir, filepath.FromSlash(logoRel))
	logoBytes, err := os.ReadFile(logoPath)
	if err != nil {
		t.Fatalf("read logo %q: %v", logoPath, err)
	}
	if ext == ".svg" {
		svgText := string(logoBytes)
		var svgRoot struct {
			XMLName xml.Name
		}
		if err := xml.Unmarshal(logoBytes, &svgRoot); err != nil {
			t.Errorf("logo.svg is not valid XML: %v", err)
		} else if svgRoot.XMLName.Local != "svg" {
			t.Errorf("logo.svg root element = %q, want svg", svgRoot.XMLName.Local)
		}
		lowerSVG := strings.ToLower(svgText)
		if !strings.Contains(lowerSVG, "<svg") {
			t.Errorf("logo.svg missing <svg element")
		}
		if strings.Contains(lowerSVG, "<script") {
			t.Errorf("logo.svg must not contain <script>")
		}
		sanitized := strings.ReplaceAll(lowerSVG, `xmlns="http://www.w3.org/2000/svg"`, "")
		if strings.Contains(sanitized, "http://") || strings.Contains(sanitized, "https://") {
			t.Errorf("logo.svg must not contain external URLs")
		}
		vbRe := regexp.MustCompile(`viewBox\s*=\s*"\s*([0-9.-]+)\s+([0-9.-]+)\s+([0-9.-]+)\s+([0-9.-]+)\s*"`)
		m := vbRe.FindStringSubmatch(svgText)
		if len(m) != 5 || m[3] != m[4] {
			t.Errorf("logo.svg must have a square viewBox, got match=%v", m)
		}
	}

	// 2. Validate mcp_config.json.
	mcpBytes, err := os.ReadFile(filepath.Join(pluginDir, "mcp_config.json"))
	if err != nil {
		t.Fatalf("read mcp_config.json: %v", err)
	}
	var mcpCfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpBytes, &mcpCfg); err != nil {
		t.Fatalf("parse mcp_config.json: %v", err)
	}
	srvCfg, ok := mcpCfg.MCPServers["arduino-mcp"]
	if !ok {
		t.Fatalf("mcp_config.json missing mcpServers[\"arduino-mcp\"]")
	}
	if srvCfg.Command != "arduino-mcp" {
		t.Errorf("mcp_config.json command = %q, want arduino-mcp", srvCfg.Command)
	}
	if srvCfg.Args == nil || len(srvCfg.Args) != 0 {
		t.Errorf("mcp_config.json args = %#v, want empty slice []", srvCfg.Args)
	}

	// 3. Validate all 3 skills.
	skills := []string{"arduino-triage", "esp-crash-decode", "serial-port-recovery"}
	for _, skill := range skills {
		p := filepath.Join(pluginDir, "skills", skill, "SKILL.md")
		data, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("read %s: %v", p, err)
			continue
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		if !strings.HasPrefix(text, "---\n") {
			t.Errorf("%s must start with YAML frontmatter", p)
			continue
		}
		endIdx := strings.Index(text[4:], "\n---\n")
		if endIdx < 0 {
			t.Errorf("%s frontmatter is not terminated", p)
			continue
		}
		fm := text[4 : 4+endIdx]
		var gotName, gotDesc string
		for _, line := range strings.Split(fm, "\n") {
			if strings.HasPrefix(line, "name:") {
				gotName = strings.TrimSpace(strings.TrimPrefix(line, "name:"))
			}
			if strings.HasPrefix(line, "description:") {
				gotDesc = strings.TrimSpace(strings.TrimPrefix(line, "description:"))
			}
		}
		if gotName != skill {
			t.Errorf("%s frontmatter name = %q, want %q", p, gotName, skill)
		}
		if gotDesc == "" {
			t.Errorf("%s frontmatter description must be non-empty", p)
		}
	}

	// 4. Validate rules/AGENTS.md (must NOT start with YAML frontmatter).
	rulesPath := filepath.Join(pluginDir, "rules", "AGENTS.md")
	rulesBytes, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatalf("read rules/AGENTS.md: %v", err)
	}
	rulesText := strings.TrimSpace(string(rulesBytes))
	if rulesText == "" {
		t.Errorf("rules/AGENTS.md must be non-empty")
	}
	if strings.HasPrefix(rulesText, "---") {
		t.Errorf("rules/AGENTS.md must not start with YAML frontmatter")
	}

	// 5. Validate plugins/arduino-mcp/README.md.
	readmeBytes, err := os.ReadFile(filepath.Join(pluginDir, "README.md"))
	if err != nil {
		t.Fatalf("read plugin README.md: %v", err)
	}
	if strings.TrimSpace(string(readmeBytes)) == "" {
		t.Errorf("plugin README.md must be non-empty")
	}
}
