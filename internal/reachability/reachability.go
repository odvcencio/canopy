// Package reachability answers whether a package transitively reaches
// sensitive capabilities (process execution, network access, file I/O, etc.)
// by walking the cross-reference call graph forward from package roots.
package reachability

import (
	"fmt"
	"slices"
	"strings"

	"m31labs.dev/canopy/pkg/capa"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

// Path is one hop in the call chain from a package root to a capability.
type Path struct {
	Package  string `json:"package"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// Finding records a single capability reachable from the target package.
type Finding struct {
	Capability string `json:"capability"`
	AttackID   string `json:"attack_id,omitempty"`
	Category   string `json:"category"`
	ReachPath  []Path `json:"reach_path"`
}

// Result is the output of a reachability analysis for one package.
type Result struct {
	Package  string    `json:"package"`
	Findings []Finding `json:"findings"`
}

// Options controls filtering and traversal limits.
type Options struct {
	Category string // filter findings to a single capability category
	AttackID string // filter findings to a single MITRE ATT&CK ID
	Depth    int    // max BFS depth (default 10)
}

// capabilityAPI maps a callee name to the capa rule that declares it sensitive.
type capabilityAPI struct {
	api  string
	rule capa.Rule
}

// Analyze walks the xref call graph forward from every callable in pkg,
// returning findings for each reachable capability API.
func Analyze(idx *model.Index, pkg string, opts Options) (*Result, error) {
	if idx == nil {
		return nil, fmt.Errorf("index is nil")
	}
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return nil, fmt.Errorf("package must not be empty")
	}

	depth := opts.Depth
	if depth <= 0 {
		depth = 10
	}

	graph, err := xref.Build(idx)
	if err != nil {
		return nil, fmt.Errorf("build xref graph: %w", err)
	}

	// Build lookup: API name -> rule(s) that declare it sensitive.
	rules := capa.BuiltinRules()
	rules = append(rules, supplyChainRules()...)
	apiLookup := buildAPILookup(rules)

	// Find root definitions: all callables in the target package.
	roots := packageRoots(&graph, pkg)
	if len(roots) == 0 {
		return &Result{Package: pkg}, nil
	}

	// BFS forward from every root.
	result := &Result{Package: pkg}
	// Deduplicate by root + capability + terminal API (the last hop of the
	// reach path). Keying only on root+capability would collapse distinct
	// APIs that satisfy the same rule (e.g. the several APIs of an AllAPIs
	// conjunction, or several AnyAPIs) into a single finding.
	seen := map[string]bool{}

	for _, root := range roots {
		bfsFindings := bfsForward(&graph, root, apiLookup, depth)
		for _, f := range bfsFindings {
			key := root.ID + "\x00" + f.Capability
			if len(f.ReachPath) > 0 {
				term := f.ReachPath[len(f.ReachPath)-1]
				key += "\x00" + term.Package + "\x00" + term.Function +
					"\x00" + term.File + "\x00" + fmt.Sprint(term.Line)
			}
			if seen[key] {
				continue
			}
			seen[key] = true

			// Apply filters.
			if opts.Category != "" && !strings.EqualFold(f.Category, opts.Category) {
				continue
			}
			if opts.AttackID != "" && !strings.EqualFold(f.AttackID, opts.AttackID) {
				continue
			}

			result.Findings = append(result.Findings, f)
		}
	}

	return result, nil
}

// packageRoots returns all callable definitions whose Package or File path
// matches the given package prefix.
func packageRoots(g *xref.Graph, pkg string) []xref.Definition {
	var roots []xref.Definition
	normalized := strings.TrimSuffix(pkg, "/")
	for _, def := range g.Definitions {
		if !def.Callable {
			continue
		}
		if def.Package == normalized || def.Package == pkg {
			roots = append(roots, def)
			continue
		}
		// Also match by file path prefix for relative paths.
		if strings.HasPrefix(def.File, normalized+"/") || strings.HasPrefix(def.File, pkg+"/") {
			roots = append(roots, def)
		}
	}
	return roots
}

// buildAPILookup indexes every API name from capa rules for O(1) lookup.
func buildAPILookup(rules []capa.Rule) map[string][]capabilityAPI {
	lookup := make(map[string][]capabilityAPI)
	for _, rule := range rules {
		for _, api := range rule.AnyAPIs {
			lookup[api] = append(lookup[api], capabilityAPI{api: api, rule: rule})
		}
		for _, api := range rule.AllAPIs {
			lookup[api] = append(lookup[api], capabilityAPI{api: api, rule: rule})
		}
	}
	return lookup
}

// bfsItem is a BFS queue entry that tracks the path from root to the current node.
type bfsItem struct {
	defID string
	path  []Path
}

// ruleAccumulator collects, for one rule reachable from one root, the
// first (shortest, BFS) reach path to each matched API. Findings for the
// rule are only emitted once the whole traversal completes and the
// accumulator shows the rule's conditions are satisfied.
type ruleAccumulator struct {
	rule     capa.Rule
	anyPaths map[string][]Path // API in rule.AnyAPIs -> first path
	allPaths map[string][]Path // API in rule.AllAPIs -> first path
	seen     map[string]bool   // API already present in order
	order    []string          // distinct matched APIs, first-encounter order
}

func newRuleAccumulator(rule capa.Rule) *ruleAccumulator {
	return &ruleAccumulator{
		rule:     rule,
		anyPaths: map[string][]Path{},
		allPaths: map[string][]Path{},
		seen:     map[string]bool{},
	}
}

func (a *ruleAccumulator) record(api string, path []Path, anyAPI, allAPI bool) {
	if anyAPI {
		if _, ok := a.anyPaths[api]; !ok {
			a.anyPaths[api] = path
		}
	}
	if allAPI {
		if _, ok := a.allPaths[api]; !ok {
			a.allPaths[api] = path
		}
	}
	if !a.seen[api] {
		a.seen[api] = true
		a.order = append(a.order, api)
	}
}

// matches reports whether every condition the rule declares is satisfied
// by the APIs reachable from the root: all of AllAPIs (if any) must be
// present, and at least one of AnyAPIs (if any) must be present. A rule
// declaring neither list matches on any recorded hit (backwards
// compatibility for lookup entries built without API lists).
func (a *ruleAccumulator) matches() bool {
	if len(a.rule.AllAPIs) > 0 {
		required := map[string]bool{}
		for _, api := range a.rule.AllAPIs {
			required[api] = true
		}
		for api := range required {
			if _, ok := a.allPaths[api]; !ok {
				return false
			}
		}
	}
	if len(a.rule.AnyAPIs) > 0 {
		return len(a.anyPaths) > 0
	}
	if len(a.rule.AllAPIs) > 0 {
		return true
	}
	return len(a.anyPaths) > 0
}

// ruleAccumulatorKey identifies a rule across the several lookup entries
// (one per API) that buildAPILookup creates for it.
func ruleAccumulatorKey(rule capa.Rule) string {
	return strings.Join([]string{
		rule.Name, rule.Category, rule.AttackID, rule.Description, rule.Confidence,
	}, "\x00")
}

// bfsForward walks the graph forward from root up to maxDepth and returns
// findings for every capability satisfied from root.
//
// AnyAPIs rules produce a finding as soon as any listed API is reached.
// AllAPIs rules are a conjunction: a finding is produced only when EVERY
// API in AllAPIs is reachable from root, so hits are accumulated during
// the traversal and evaluated afterwards. When a rule declares both
// lists, both conditions must hold. Satisfied rules emit one finding per
// distinct matched API (in first-encounter order), each carrying the
// first reach path to that API, so distinct APIs are not collapsed.
func bfsForward(g *xref.Graph, root xref.Definition, apiLookup map[string][]capabilityAPI, maxDepth int) []Finding {
	visited := map[string]bool{root.ID: true}
	queue := []bfsItem{{
		defID: root.ID,
		path: []Path{{
			Package:  root.Package,
			Function: root.Name,
			File:     root.File,
			Line:     root.StartLine,
		}},
	}}

	accs := map[string]*ruleAccumulator{}
	var accOrder []string // accumulator keys in first-encounter order

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		if len(current.path) > maxDepth {
			continue
		}

		for _, edge := range g.OutgoingEdges(current.defID) {
			callee := g.EdgeCallee(edge)
			if callee == nil {
				continue
			}

			nextPath := make([]Path, len(current.path), len(current.path)+1)
			copy(nextPath, current.path)
			nextPath = append(nextPath, Path{
				Package:  callee.Package,
				Function: callee.Name,
				File:     callee.File,
				Line:     callee.StartLine,
			})

			// Record the hit against every rule declaring this API;
			// satisfaction is decided after the traversal (see matches).
			if caps, ok := apiLookup[callee.Name]; ok {
				for _, cap := range caps {
					anyAPI := slices.Contains(cap.rule.AnyAPIs, callee.Name)
					allAPI := slices.Contains(cap.rule.AllAPIs, callee.Name)
					if !anyAPI && !allAPI {
						// Lookup entry without API lists: preserve the
						// historical any-hit behaviour.
						anyAPI = true
					}
					key := ruleAccumulatorKey(cap.rule)
					acc, ok := accs[key]
					if !ok {
						acc = newRuleAccumulator(cap.rule)
						accs[key] = acc
						accOrder = append(accOrder, key)
					}
					acc.record(callee.Name, nextPath, anyAPI, allAPI)
				}
			}

			if !visited[callee.ID] {
				visited[callee.ID] = true
				queue = append(queue, bfsItem{
					defID: callee.ID,
					path:  nextPath,
				})
			}
		}
	}

	var findings []Finding
	for _, key := range accOrder {
		acc := accs[key]
		if !acc.matches() {
			continue
		}
		for _, api := range acc.order {
			path := acc.allPaths[api]
			if path == nil {
				path = acc.anyPaths[api]
			}
			if path == nil {
				continue
			}
			findings = append(findings, Finding{
				Capability: acc.rule.Name,
				AttackID:   acc.rule.AttackID,
				Category:   acc.rule.Category,
				ReachPath:  path,
			})
		}
	}

	return findings
}

// supplyChainRules returns additional rules focused on supply-chain relevant
// APIs across Go, Python, JavaScript, and system-level calls.
func supplyChainRules() []capa.Rule {
	return []capa.Rule{
		{
			Name: "Process Execution", Description: "Spawns external processes",
			AttackID: "T1059", Category: "process_execution",
			AnyAPIs: []string{
				"Command", "CommandContext", "Run", "Start", "Output", "CombinedOutput",
				"StartProcess", "Exec", "Popen", "call", "check_output", "check_call",
				"execFile", "spawn", "fork",
			},
			Confidence: "high",
		},
		{
			Name: "Network Access", Description: "Makes outbound network requests",
			AttackID: "T1071", Category: "network_access",
			AnyAPIs: []string{
				"Get", "Post", "PostForm", "Do", "Head", "NewRequest",
				"Dial", "DialContext", "DialTLS", "ListenAndServe", "ListenAndServeTLS",
				"Fetch", "request", "urlopen", "urlretrieve",
			},
			Confidence: "high",
		},
		{
			Name: "File System Access", Description: "Reads, writes, or modifies files",
			AttackID: "T1005", Category: "file_access",
			AnyAPIs: []string{
				"Open", "Create", "OpenFile", "ReadFile", "WriteFile",
				"Remove", "RemoveAll", "Rename", "Mkdir", "MkdirAll",
				"Chmod", "Chown", "Symlink", "Link",
				"readFile", "writeFile", "readFileSync", "writeFileSync",
				"unlink", "unlinkSync",
			},
			Confidence: "medium",
		},
		{
			Name: "Environment Access", Description: "Reads or modifies environment variables",
			AttackID: "T1082", Category: "environment_access",
			AnyAPIs: []string{
				"Getenv", "LookupEnv", "Setenv", "Unsetenv", "Environ",
				"getenv", "setenv", "putenv",
			},
			Confidence: "low",
		},
		{
			Name: "Code Evaluation", Description: "Evaluates code at runtime",
			AttackID: "T1059", Category: "code_eval",
			AnyAPIs: []string{
				"eval", "Eval", "exec", "compile",
				"RunString", "Interpret",
			},
			Confidence: "high",
		},
		{
			Name: "Unsafe Memory", Description: "Uses unsafe pointer or memory operations",
			AttackID: "T1055", Category: "unsafe_memory",
			AnyAPIs: []string{
				"Pointer", "NewPointer", "Offsetof", "Sizeof",
				"Slice", "SliceData", "StringData",
			},
			Confidence: "medium",
		},
	}
}
