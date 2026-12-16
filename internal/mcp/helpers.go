package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"m31labs.dev/canopy/pkg/contextbundle"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

func (s *Service) resolveTarget(cachePath, target string) (string, string) {
	cachePath = strings.TrimSpace(cachePath)
	target = strings.TrimSpace(target)
	if cachePath == "" && target == "" {
		target = s.defaultRoot
	}
	return cachePath, target
}

// defaultLoadTimeout bounds index loads that have no caller deadline.
const defaultLoadTimeout = 2 * time.Minute

// boundedLoadContext returns parent unchanged when it already carries a
// deadline; otherwise it adds defaultLoadTimeout. Caller cancellation is
// always preserved.
func boundedLoadContext(parent context.Context) (context.Context, context.CancelFunc) {
	if _, ok := parent.Deadline(); ok {
		return parent, func() {}
	}
	return context.WithTimeout(parent, defaultLoadTimeout)
}

func (s *Service) loadOrBuild(cachePath string, target string) (*model.Index, error) {
	cachePath, target = s.resolveTarget(cachePath, target)
	ctx, cancel := boundedLoadContext(context.Background())
	defer cancel()
	idx, _, err := s.workspaceManager().SnapshotWithCache(ctx, target, cachePath)
	return idx, err
}

type SnapshotStats struct {
	Duration time.Duration
}

func (s *Service) loadOrBuildWithStats(cachePath, target string) (*model.Index, SnapshotStats, error) {
	started := time.Now()
	idx, err := s.loadOrBuild(cachePath, target)
	return idx, SnapshotStats{Duration: time.Since(started)}, err
}

func (s *Service) loadIndexFromSource(pathArg, cacheArg string) (*model.Index, error) {
	return s.loadOrBuild(cacheArg, pathArg)
}

func (s *Service) loadFilteredIndex(cachePath, target string, includeGenerated bool, generator string) (*model.Index, error) {
	cachePath, target = s.resolveTarget(cachePath, target)
	idx, _, err := s.workspaceManager().FilteredSnapshot(context.Background(), target, cachePath, includeGenerated, generator)
	return idx, err
}

func (s *Service) loadFilteredIndexAndGraph(cachePath, target string, includeGenerated bool, generator string) (*model.Index, *xref.Graph, contextbundle.Snapshot, error) {
	cachePath, target = s.resolveTarget(cachePath, target)
	return s.workspaceManager().FilteredSnapshotAndGraph(context.Background(), target, cachePath, includeGenerated, generator)
}

func requireStringArg(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return "", fmt.Errorf("missing required argument %q", key)
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("argument %q must be a string, got %T", key, raw)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("missing required argument %q", key)
	}
	return value, nil
}

func optionalStringSliceArgStrict(args map[string]any, key string) ([]string, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil, nil
	}
	var values []string
	switch typed := raw.(type) {
	case string:
		values = []string{typed}
	case []string:
		values = typed
	case []any:
		values = make([]string, 0, len(typed))
		for i, item := range typed {
			value, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("argument %q item %d must be a string, got %T", key, i, item)
			}
			values = append(values, value)
		}
	default:
		return nil, fmt.Errorf("argument %q must be a string or array of strings, got %T", key, raw)
	}
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			filtered = append(filtered, value)
		}
	}
	return filtered, nil
}

func requiredStringArg(args map[string]any, key string) (string, error) {
	value := stringArg(args, key)
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("missing required argument %q", key)
	}
	return value, nil
}

func stringArg(args map[string]any, key string) string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return ""
	}
	value, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

func (s *Service) stringArgOrDefault(args map[string]any, key, fallback string) string {
	value := stringArg(args, key)
	if value == "" {
		return fallback
	}
	return value
}

func intArg(args map[string]any, key string, fallback int) int {
	raw, ok := args[key]
	if !ok || raw == nil {
		return fallback
	}
	switch typed := raw.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	default:
		return fallback
	}
}

func floatArg(args map[string]any, key string, fallback float64) float64 {
	raw, ok := args[key]
	if !ok || raw == nil {
		return fallback
	}
	switch typed := raw.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	default:
		return fallback
	}
}

func boolArg(args map[string]any, key string, fallback bool) bool {
	raw, ok := args[key]
	if !ok || raw == nil {
		return fallback
	}
	value, ok := raw.(bool)
	if !ok {
		return fallback
	}
	return value
}

func stringSliceArg(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	switch typed := raw.(type) {
	case string:
		value := strings.TrimSpace(typed)
		if value == "" {
			return nil
		}
		return []string{value}
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				continue
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			values = append(values, text)
		}
		return values
	default:
		return nil
	}
}

// applyGeneratedFilter removes generated files unless includeGenerated is true.
// If generator is non-empty, it filters to only files from that generator
// (or "human" for non-generated files).
func applyGeneratedFilter(idx *model.Index, includeGenerated bool, generator string) *model.Index {
	if idx == nil {
		return nil
	}
	if generator != "" {
		return idx.FilterByGenerator(generator)
	}
	if includeGenerated {
		return idx
	}
	for i := range idx.Files {
		if idx.Files[i].Generated != nil {
			return idx.WithoutGenerated()
		}
	}
	return idx
}

func compactNodeText(text string) string {
	trimmed := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	const maxLen = 160
	if len(trimmed) <= maxLen {
		return trimmed
	}
	return trimmed[:maxLen] + "..."
}

func deadKindAllowed(definition xref.Definition, mode string) bool {
	switch mode {
	case "callable":
		return definition.Callable
	case "function":
		return definition.Kind == "function_definition"
	case "method":
		return definition.Kind == "method_definition"
	default:
		return false
	}
}

// isEntrypointDefinition returns true for Go main/init functions.
// Used by call_report.go; new dead-code logic should use roots.Analyzer.
func isEntrypointDefinition(definition xref.Definition) bool {
	if definition.Kind != "function_definition" {
		return false
	}
	return definition.Name == "main" || definition.Name == "init"
}

// isTestSourceFile returns true for Go _test.go files.
// Used by call_report.go; new dead-code logic should use roots.Analyzer.
func isTestSourceFile(path string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(path)), "_test.go")
}
