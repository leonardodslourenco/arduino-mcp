package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const maxSketchYAMLBytes = 256 * 1024

type boardListCache struct {
	loaded bool
	ports  []arduino.DetectedPort
}

func (c *boardListCache) get(ctx context.Context, cli arduino.Client) ([]arduino.DetectedPort, error) {
	if c != nil && c.loaded {
		return c.ports, nil
	}
	ports, err := cli.BoardList(ctx)
	if err != nil {
		return nil, err
	}
	if c != nil {
		c.loaded = true
		c.ports = ports
	}
	return ports, nil
}

// resolveFQBN determines the target FQBN using the precedence:
// explicit > sketch.yaml > latest .arduino-mcp-manifest.json > unique detected board.
func (s *DoctorService) resolveFQBN(ctx context.Context, explicitFQBN, sketchAbs, buildAbs, preferredPort string) (string, error) {
	return s.resolveFQBNWithCache(ctx, explicitFQBN, sketchAbs, buildAbs, preferredPort, nil)
}

func (s *DoctorService) resolveFQBNWithCache(ctx context.Context, explicitFQBN, sketchAbs, buildAbs, preferredPort string, blCache *boardListCache) (string, error) {
	if strings.TrimSpace(explicitFQBN) != "" {
		if err := fsguard.ValidateFQBN(explicitFQBN); err != nil {
			return "", err
		}
		return explicitFQBN, nil
	}

	// Priority 1: Safe bounded sketch.yaml in sketchAbs.
	if sketchAbs != "" {
		fqbn, found, err := readFQBNFromSketchYAML(sketchAbs)
		if err != nil {
			return "", err
		}
		if found {
			if err := fsguard.ValidateFQBN(fqbn); err != nil {
				return "", domain.WrapError(
					domain.ErrValidation,
					fmt.Sprintf("invalid FQBN %q in sketch.yaml", fqbn),
					"Fix default_fqbn or profiles.<name>.fqbn in sketch.yaml, or pass fqbn explicitly.",
					err,
				)
			}
			return fqbn, nil
		}
	}

	// Priority 2: Latest .arduino-mcp-manifest.json in buildAbs.
	if buildAbs != "" {
		manifest, found, err := artifacts.ReadManifest(buildAbs)
		if err != nil {
			if domain.IsCode(err, domain.ErrWorkspaceEscape) {
				return "", err
			}
			if domain.IsCode(err, domain.ErrParseJSON) {
				s.logger.Warn("ignoring corrupt build manifest during FQBN inference",
					"build_path", buildAbs,
					"error", err,
				)
			} else {
				return "", err
			}
		} else if found && strings.TrimSpace(manifest.FQBN) != "" {
			if err := fsguard.ValidateFQBN(manifest.FQBN); err != nil {
				return "", err
			}
			return manifest.FQBN, nil
		}
	}

	// Priority 3: Unique detected board via arduino-cli board list.
	detected, err := blCache.get(ctx, s.cli)
	if err != nil {
		return "", err
	}

	preferredPort = strings.TrimSpace(preferredPort)
	if preferredPort != "" {
		wantKey, kErr := fsguard.NormalizePortKey(preferredPort)
		if kErr != nil {
			return "", kErr
		}
		seen := make(map[string]struct{})
		var portFQBNs []string
		matchedPort := false
		for _, dp := range detected {
			dpKey, dpErr := fsguard.NormalizePortKey(dp.Address)
			if dpErr != nil || dpKey != wantKey {
				continue
			}
			matchedPort = true
			for _, mb := range dp.MatchingBoards {
				fqbn := strings.TrimSpace(mb.FQBN)
				if fqbn == "" {
					continue
				}
				if _, dup := seen[fqbn]; dup {
					continue
				}
				seen[fqbn] = struct{}{}
				portFQBNs = append(portFQBNs, fqbn)
			}
		}
		sort.Strings(portFQBNs)
		switch len(portFQBNs) {
		case 1:
			if err := fsguard.ValidateFQBN(portFQBNs[0]); err != nil {
				return "", err
			}
			return portFQBNs[0], nil
		case 0:
			msg := fmt.Sprintf("unable to infer board FQBN: no matching board detected on port %s", preferredPort)
			if !matchedPort {
				msg = fmt.Sprintf("unable to infer board FQBN: port %s was not found in board_list output", preferredPort)
			}
			hint := "Pass fqbn explicitly or define default_fqbn in sketch.yaml."
			if others := uniqueSortedFQBNs(detected); len(others) > 0 {
				hint = fmt.Sprintf("Pass fqbn explicitly or define default_fqbn in sketch.yaml. Detected FQBNs on other ports: %s.", strings.Join(others, ", "))
			}
			return "", domain.NewError(
				domain.ErrValidation,
				msg,
				hint,
			).WithDetails(map[string]any{
				"port":       preferredPort,
				"candidates": []string{},
			})
		default:
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("multiple matching boards found on port %s; fqbn could not be uniquely inferred", preferredPort),
				"Specify fqbn explicitly or define default_fqbn in sketch.yaml.",
			).WithDetails(map[string]any{
				"port":       preferredPort,
				"candidates": portFQBNs,
			})
		}
	}

	candidates := uniqueSortedFQBNs(detected)

	switch len(candidates) {
	case 1:
		if err := fsguard.ValidateFQBN(candidates[0]); err != nil {
			return "", err
		}
		return candidates[0], nil
	case 0:
		return "", domain.NewError(
			domain.ErrValidation,
			"unable to infer board FQBN: no matching boards detected",
			"Pass fqbn explicitly, add default_fqbn to sketch.yaml, or connect a supported board.",
		).WithDetails(map[string]any{"candidates": []string{}})
	default:
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("unable to infer board FQBN: %d distinct matching boards detected", len(candidates)),
			"Specify fqbn explicitly, define default_fqbn in sketch.yaml, or pass the target port.",
		).WithDetails(map[string]any{"candidates": candidates})
	}
}

func uniqueSortedFQBNs(detected []arduino.DetectedPort) []string {
	seen := make(map[string]struct{})
	candidates := make([]string, 0)
	for _, dp := range detected {
		for _, mb := range dp.MatchingBoards {
			fqbn := strings.TrimSpace(mb.FQBN)
			if fqbn == "" {
				continue
			}
			if _, dup := seen[fqbn]; dup {
				continue
			}
			seen[fqbn] = struct{}{}
			candidates = append(candidates, fqbn)
		}
	}
	sort.Strings(candidates)
	return candidates
}

// resolvePort determines the target serial port using the precedence:
// explicit > unique active monitor session > unique valid detected board_list port.
func (s *DoctorService) resolvePort(ctx context.Context, explicitPort string) (string, error) {
	return s.resolvePortWithCache(ctx, explicitPort, nil)
}

func (s *DoctorService) resolvePortWithCache(ctx context.Context, explicitPort string, blCache *boardListCache) (string, error) {
	if strings.TrimSpace(explicitPort) != "" {
		if err := fsguard.ValidatePort(explicitPort); err != nil {
			return "", err
		}
		return explicitPort, nil
	}

	// Priority 1: Active monitor sessions.
	states := s.serial.ListStates()
	activeSeen := make(map[string]struct{})
	activePorts := make([]string, 0)
	for _, st := range states {
		if st.State == domain.PortStateClosed {
			continue
		}
		key := st.NormalizedKey
		if key == "" {
			norm, err := fsguard.NormalizePortKey(st.Port)
			if err != nil {
				continue
			}
			key = norm
		}
		if _, dup := activeSeen[key]; dup {
			continue
		}
		activeSeen[key] = struct{}{}
		activePorts = append(activePorts, st.Port)
	}
	sort.Strings(activePorts)
	if len(activePorts) == 1 {
		if err := fsguard.ValidatePort(activePorts[0]); err != nil {
			return "", err
		}
		return activePorts[0], nil
	}
	if len(activePorts) > 1 {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("unable to infer serial port: %d active monitor sessions found", len(activePorts)),
			"Specify port explicitly from details.candidates.",
		).WithDetails(map[string]any{
			"candidates": activePorts,
			"source":     "active_sessions",
		})
	}

	// Priority 2: Unique valid detected serial port via board_list.
	detected, err := blCache.get(ctx, s.cli)
	if err != nil {
		return "", err
	}
	seen := make(map[string]struct{})
	candidates := make([]string, 0)
	for _, dp := range detected {
		if err := fsguard.ValidatePort(dp.Address); err != nil {
			continue
		}
		key, err := fsguard.NormalizePortKey(dp.Address)
		if err != nil {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		candidates = append(candidates, dp.Address)
	}
	sort.Strings(candidates)

	switch len(candidates) {
	case 1:
		return candidates[0], nil
	case 0:
		return "", domain.NewError(
			domain.ErrValidation,
			"unable to infer serial port: no valid serial ports detected",
			"Connect a board or specify port explicitly (e.g., COM5 or /dev/ttyUSB0).",
		).WithDetails(map[string]any{"candidates": []string{}})
	default:
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("unable to infer serial port: %d serial ports detected", len(candidates)),
			"Specify port explicitly from details.candidates.",
		).WithDetails(map[string]any{
			"candidates": candidates,
			"source":     "board_list",
		})
	}
}

func readFQBNFromSketchYAML(sketchAbs string) (string, bool, error) {
	root, err := os.OpenRoot(sketchAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to open sketch directory %q for sketch.yaml", sketchAbs),
			"Verify sketch directory permissions.",
			err,
		)
	}
	defer root.Close()

	const name = "sketch.yaml"
	linfo, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, domain.WrapError(
			domain.ErrValidation,
			"failed to inspect sketch.yaml",
			"Verify sketch.yaml permissions.",
			err,
		)
	}
	if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return "", false, domain.NewError(
			domain.ErrWorkspaceEscape,
			"sketch.yaml must not be a symlink or reparse point",
			"Replace sketch.yaml with a regular file inside the sketch directory.",
		)
	}
	if !linfo.Mode().IsRegular() {
		return "", false, domain.NewError(
			domain.ErrValidation,
			"sketch.yaml is not a regular file",
			"Replace sketch.yaml with a regular file inside the sketch directory.",
		)
	}

	f, err := fsguard.OpenRootRegularNoFollow(root, name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, domain.WrapError(
			domain.ErrWorkspaceEscape,
			"sketch.yaml failed safe root-confined open",
			"Ensure sketch.yaml is a regular file inside the sketch directory.",
			err,
		)
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return "", false, domain.WrapError(domain.ErrValidation, "failed to stat sketch.yaml", "", err)
	}
	if !finfo.Mode().IsRegular() {
		return "", false, domain.NewError(
			domain.ErrValidation,
			"sketch.yaml is not a regular file",
			"Replace sketch.yaml with a regular file inside the sketch directory.",
		)
	}
	if !os.SameFile(linfo, finfo) {
		return "", false, domain.NewError(
			domain.ErrWorkspaceEscape,
			"sketch.yaml changed while opening",
			"Ensure no concurrent process replaces sketch.yaml during FQBN inference.",
		)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxSketchYAMLBytes+1))
	if err != nil {
		return "", false, domain.WrapError(domain.ErrValidation, "failed to read sketch.yaml", "", err)
	}
	if len(data) > maxSketchYAMLBytes {
		return "", false, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("sketch.yaml exceeds maximum allowed size of %d bytes", maxSketchYAMLBytes),
			"Keep sketch.yaml concise or pass fqbn explicitly.",
		)
	}

	fqbn, err := parseSketchYAML(data)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(fqbn) == "" {
		return "", false, nil
	}
	return fqbn, true, nil
}

// parseSketchYAML parses the minimal Arduino CLI sketch.yaml subset needed for
// FQBN inference: top-level default_fqbn, and default_profile combined with
// profiles.<name>.fqbn, while strictly respecting indentation levels.
func parseSketchYAML(data []byte) (string, error) {
	// Strip UTF-8 BOM if present.
	if len(data) >= 3 && data[0] == 0xef && data[1] == 0xbb && data[2] == 0xbf {
		data = data[3:]
	}

	var (
		defaultFQBN          string
		defaultProfile       string
		profiles             = make(map[string]string)
		inProfiles           bool
		currentProfile       string
		currentProfileIndent = -1
		profileFieldIndent   = -1
	)

	lines := strings.Split(string(data), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		cleaned := stripYAMLComment(line)
		if strings.TrimSpace(cleaned) == "" {
			continue
		}

		indent := countLeadingSpaces(cleaned)
		trimmed := cleaned[indent:]

		// Skip YAML sequence items (e.g., under platforms: / libraries:) so keys inside
		// sequence elements never collide with profile-level fqbn.
		if strings.HasPrefix(trimmed, "-") && (len(trimmed) == 1 || trimmed[1] == ' ' || trimmed[1] == '\t') {
			continue
		}

		key, val, ok := splitYAMLKeyValue(trimmed)
		if !ok {
			continue
		}
		key = unquoteYAMLScalar(key)
		val = unquoteYAMLScalar(val)

		if indent == 0 {
			inProfiles = false
			currentProfile = ""
			currentProfileIndent = -1
			profileFieldIndent = -1

			switch key {
			case "default_fqbn":
				defaultFQBN = val
			case "default_profile":
				defaultProfile = val
			case "profiles":
				if val == "" {
					inProfiles = true
				}
			}
			continue
		}

		if !inProfiles {
			continue
		}

		if currentProfileIndent == -1 || indent == currentProfileIndent {
			if val == "" {
				currentProfile = key
				currentProfileIndent = indent
				profileFieldIndent = -1
			}
			continue
		}

		if indent < currentProfileIndent {
			// Dedented unexpectedly within profiles block; reset state safely.
			currentProfile = ""
			currentProfileIndent = -1
			profileFieldIndent = -1
			continue
		}

		if currentProfile == "" {
			continue
		}

		// Record the indentation of direct fields under the current profile entry.
		// Any deeper indentation (e.g., nested mappings under platforms:) is ignored.
		if profileFieldIndent == -1 || indent < profileFieldIndent {
			profileFieldIndent = indent
		}
		if indent == profileFieldIndent && key == "fqbn" {
			profiles[currentProfile] = val
		}
	}

	if strings.TrimSpace(defaultFQBN) != "" {
		return strings.TrimSpace(defaultFQBN), nil
	}
	if dp := strings.TrimSpace(defaultProfile); dp != "" {
		if fqbn, ok := profiles[dp]; ok && strings.TrimSpace(fqbn) != "" {
			return strings.TrimSpace(fqbn), nil
		}
	}
	return "", nil
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func stripYAMLComment(line string) string {
	var (
		inSingle bool
		inDouble bool
	)
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '#':
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

func splitYAMLKeyValue(trimmed string) (key, val string, ok bool) {
	var (
		inSingle bool
		inDouble bool
	)
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(trimmed) && trimmed[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(trimmed) {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case ':':
			if i+1 == len(trimmed) || trimmed[i+1] == ' ' || trimmed[i+1] == '\t' {
				return strings.TrimSpace(trimmed[:i]), strings.TrimSpace(trimmed[i+1:]), true
			}
		}
	}
	return "", "", false
}

func unquoteYAMLScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return strings.TrimSpace(u)
		}
		inner := s[1 : len(s)-1]
		inner = strings.ReplaceAll(inner, `\"`, `"`)
		inner = strings.ReplaceAll(inner, `\\`, `\`)
		return strings.TrimSpace(inner)
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		inner := s[1 : len(s)-1]
		return strings.TrimSpace(strings.ReplaceAll(inner, "''", "'"))
	}
	return s
}
