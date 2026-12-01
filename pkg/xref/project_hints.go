package xref

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type pathAliasRule struct {
	prefix  string
	suffix  string
	targets []string // each may contain at most one "*"
}

// projectModuleHints holds workspace-level module and path-alias hints
// discovered from go.mod, tsconfig.json/jsconfig.json, package.json,
// Cargo.toml, and pyproject.toml at the index root.
type projectModuleHints struct {
	goModule      string
	tsBaseURL     string
	tsPaths       []pathAliasRule
	pkgName       string
	pkgImports    []pathAliasRule
	cargoCrate    string
	hasCargo      bool
	pythonSrcDir  string
	pythonPackage string
}

func loadProjectModuleHints(root string) projectModuleHints {
	hints := projectModuleHints{
		goModule: modulePathFromRoot(root),
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return hints
	}

	loadTSConfigHints(root, &hints)
	loadPackageJSONHints(root, &hints)
	loadCargoTomlHints(root, &hints)
	loadPyprojectHints(root, &hints)
	return hints
}

func loadTSConfigHints(root string, hints *projectModuleHints) {
	for _, name := range []string{"tsconfig.json", "jsconfig.json"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			continue
		}
		cleaned := stripJSONC(data)
		var cfg struct {
			CompilerOptions struct {
				BaseURL string              `json:"baseUrl"`
				Paths   map[string][]string `json:"paths"`
			} `json:"compilerOptions"`
		}
		if err := json.Unmarshal(cleaned, &cfg); err != nil {
			continue
		}
		baseURL := normalizePathKey(cfg.CompilerOptions.BaseURL)
		if baseURL == "." {
			baseURL = ""
		}
		if baseURL != "" && hints.tsBaseURL == "" {
			hints.tsBaseURL = baseURL
		}
		for pattern, targets := range cfg.CompilerOptions.Paths {
			resolvedTargets := make([]string, 0, len(targets))
			for _, target := range targets {
				t := strings.TrimSpace(target)
				if t == "" {
					continue
				}
				if baseURL != "" && !strings.HasPrefix(t, "/") {
					t = filepath.ToSlash(filepath.Join(baseURL, t))
				} else {
					t = filepath.ToSlash(filepath.Clean(t))
				}
				t = strings.TrimPrefix(t, "./")
				resolvedTargets = append(resolvedTargets, t)
			}
			if rule, ok := compilePathAliasRule(pattern, resolvedTargets); ok {
				hints.tsPaths = append(hints.tsPaths, rule)
			}
		}
		break
	}
}

func loadPackageJSONHints(root string, hints *projectModuleHints) {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return
	}
	var pkg struct {
		Name    string                     `json:"name"`
		Imports map[string]json.RawMessage `json:"imports"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return
	}
	hints.pkgName = strings.TrimSpace(pkg.Name)
	for pattern, raw := range pkg.Imports {
		targets := extractPackageImportTargets(raw)
		if rule, ok := compilePathAliasRule(pattern, targets); ok {
			hints.pkgImports = append(hints.pkgImports, rule)
		}
	}
}

func extractPackageImportTargets(raw json.RawMessage) []string {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if cleaned := cleanRelativeTarget(single); cleaned != "" {
			return []string{cleaned}
		}
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	var out []string
	for _, v := range obj {
		out = append(out, extractPackageImportTargets(v)...)
	}
	return out
}

func cleanRelativeTarget(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(raw))
	cleaned = strings.TrimPrefix(cleaned, "./")
	return cleaned
}

func loadCargoTomlHints(root string, hints *projectModuleHints) {
	file, err := os.Open(filepath.Join(root, "Cargo.toml"))
	if err != nil {
		return
	}
	defer file.Close()
	hints.hasCargo = true

	section := ""
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section == "package" {
			if k, v, ok := parseSimpleTomlKV(line); ok && k == "name" && v != "" {
				hints.cargoCrate = strings.ReplaceAll(v, "-", "_")
				return
			}
		}
	}
}

func loadPyprojectHints(root string, hints *projectModuleHints) {
	file, err := os.Open(filepath.Join(root, "pyproject.toml"))
	if err != nil {
		return
	}
	defer file.Close()

	if info, statErr := os.Stat(filepath.Join(root, "src")); statErr == nil && info.IsDir() {
		hints.pythonSrcDir = "src"
	}

	section := ""
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section == "project" || section == "tool.poetry" {
			if k, v, ok := parseSimpleTomlKV(line); ok && k == "name" && v != "" {
				hints.pythonPackage = strings.ReplaceAll(v, "-", "_")
				return
			}
		}
	}
}

func parseSimpleTomlKV(line string) (string, string, bool) {
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return "", "", false
	}
	key := strings.TrimSpace(line[:eq])
	val := strings.TrimSpace(line[eq+1:])
	val = strings.Trim(val, `"'`)
	return key, val, true
}

func compilePathAliasRule(pattern string, targets []string) (pathAliasRule, bool) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || len(targets) == 0 {
		return pathAliasRule{}, false
	}
	if star := strings.IndexByte(pattern, '*'); star >= 0 {
		return pathAliasRule{
			prefix:  pattern[:star],
			suffix:  pattern[star+1:],
			targets: targets,
		}, true
	}
	return pathAliasRule{
		prefix:  pattern,
		targets: targets,
	}, true
}

func (r pathAliasRule) match(imp string) ([]string, bool) {
	if r.suffix == "" && !strings.Contains(r.prefix, "*") {
		// Check whether targets contain wildcard or exact match.
		hasWildcard := false
		for _, t := range r.targets {
			if strings.Contains(t, "*") {
				hasWildcard = true
				break
			}
		}
		if !hasWildcard {
			if imp != r.prefix {
				return nil, false
			}
			return r.targets, true
		}
	}
	if !strings.HasPrefix(imp, r.prefix) || !strings.HasSuffix(imp, r.suffix) {
		return nil, false
	}
	if len(imp) < len(r.prefix)+len(r.suffix) {
		return nil, false
	}
	captured := imp[len(r.prefix) : len(imp)-len(r.suffix)]
	out := make([]string, 0, len(r.targets))
	for _, target := range r.targets {
		resolved := strings.Replace(target, "*", captured, 1)
		resolved = filepath.ToSlash(filepath.Clean(resolved))
		resolved = strings.TrimPrefix(resolved, "./")
		if resolved != "" {
			out = append(out, resolved)
		}
	}
	return out, len(out) > 0
}

func (h projectModuleHints) resolveAliasPaths(imp string) []string {
	var out []string
	for _, rule := range h.tsPaths {
		if matched, ok := rule.match(imp); ok {
			out = append(out, matched...)
		}
	}
	for _, rule := range h.pkgImports {
		if matched, ok := rule.match(imp); ok {
			out = append(out, matched...)
		}
	}
	if h.pkgName != "" && strings.HasPrefix(imp, h.pkgName+"/") {
		rest := strings.TrimPrefix(imp, h.pkgName+"/")
		rest = filepath.ToSlash(filepath.Clean(rest))
		if rest != "" && rest != "." {
			out = append(out, rest)
			out = append(out, filepath.ToSlash(filepath.Join("src", rest)))
		}
	}
	if h.tsBaseURL != "" && !strings.HasPrefix(imp, ".") && !strings.HasPrefix(imp, "/") && !strings.Contains(imp, ":") && !strings.HasPrefix(imp, "@") {
		joined := filepath.ToSlash(filepath.Clean(filepath.Join(h.tsBaseURL, imp)))
		if joined != "" && joined != "." {
			out = append(out, joined)
		}
	}
	return out
}

// stripJSONC strips // line comments, /* */ block comments, and trailing commas
// before ] or } so real-world tsconfig.json files unmarshal cleanly.
func stripJSONC(data []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(data))
	inString := false
	escaped := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			buf.WriteByte(c)
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			buf.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(data) {
			if data[i+1] == '/' {
				i += 2
				for i < len(data) && data[i] != '\n' {
					i++
				}
				if i < len(data) {
					buf.WriteByte('\n')
				}
				continue
			}
			if data[i+1] == '*' {
				i += 2
				for i+1 < len(data) && !(data[i] == '*' && data[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		buf.WriteByte(c)
	}
	// Strip trailing commas before '}' or ']'.
	raw := buf.Bytes()
	out := make([]byte, 0, len(raw))
	inString = false
	escaped = false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			out = append(out, c)
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}
