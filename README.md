# canopy

[![Go Reference](https://pkg.go.dev/badge/m31labs.dev/canopy.svg)](https://pkg.go.dev/m31labs.dev/canopy)
[![CI](https://github.com/odvcencio/canopy/actions/workflows/ci.yml/badge.svg)](https://github.com/odvcencio/canopy/actions/workflows/ci.yml)
[![Release](https://github.com/odvcencio/canopy/actions/workflows/release.yml/badge.svg)](https://github.com/odvcencio/canopy/actions/workflows/release.yml)

Structural code analysis toolkit powered by [gotreesitter](https://github.com/odvcencio/gotreesitter). AST-based indexing, search, call graph analysis, security intelligence, architecture governance, and AI agent integration across 206+ languages.

## Agent Skill

Agents helping someone use Canopy should read the canonical M31 Labs skill: [using-canopy](https://github.com/odvcencio/m31labs-skills/blob/main/skills/using-canopy/SKILL.md).

## Install

```bash
go install m31labs.dev/canopy/cmd/canopy@latest
```

## Quickstart

```bash
# Build a structural index
canopy index build .

# Search for symbols
canopy search refs ParseConfig .

# Check code quality (CI gate)
canopy analyze check --max-cyclomatic 30

# Inspect parser gaps and fail on incomplete or unknown receipts
canopy index coverage . --strict

# Full executive report
canopy analyze report --format markdown

# Run MCP server for AI agents
canopy mcp --root .
```

## Current Main (`v0.20.0`)

Current main runs on a `gotreesitter` 1.0 snapshot (`v1.0.0-rc.2.0.20261216030010-688b8b00754d`)
and `m31labs.dev/turboquant v0.3.0`:

- **Parser Coverage Receipts (Schema `0.3.0`)**: Per-file parser-health
  receipts distinguish `clean`, `partial`, `stopped`, `generated`, and `unknown`
  outcomes (exposed via `canopy index coverage` and `gts_coverage`). A `clean`
  receipt means no actionable parser gap was detected; it is not a proof that a
  grammar or tags query models every construct.

- **TurboQuant Semantic Index (`pkg/vectorindex`)**: Compact `CTQV` binary
  semantic index with incremental file upserts/deletes (`LoadOrBuild`,
  `.canopyvectors`), Hybrid BM25 + TurboQuant Reciprocal Rank Fusion
  (`canopy search semantic --hybrid`), and `WorkspaceManager`-cached MCP search
  (`canopy_semantic_search`).
- **Hybrid Graph + Semantic Intelligence**: `pkg/contextbundle` combines
  Personalized PageRank (`ppr_graph_proximity`) with TurboQuant semantic
  similarity; `pkg/similarity` adds sub-millisecond `FastScan` clone detection;
  `internal/federation` supports federated semantic search and cross-repo clones.
- **Native Graft & Git VCS Feeds**: `pkg/feeds/vcs` and `pkg/hotspot` detect
  `.graft/` repositories for entity-level blame, churn, and semantic drift with
  automatic Git fallback.
- **Bounded Indexing & Incremental Refresh**: Auto-discovered indexes refresh
  incrementally when source metadata changes (`GOMEMLIMIT`,
  `GTS_MAX_CONCURRENT`, `CANOPY_INDEX_GC_EVERY`).

Call graph roots can be narrowed with `--file` or `path/to/file.go:Name` when multiple definitions share a name.

## Commands

### Index — Build and manage structural indexes

| Command | Description |
|---------|-------------|
| `canopy index build [path]` | Build/incrementally update index with watch mode |
| `canopy index map` | Structural table-of-contents for indexed files |
| `canopy index files` | List files with density filters and sorting |
| `canopy index stats` | Codebase metrics: symbol counts, language breakdown |
| `canopy index diff` | Compare structural changes between two snapshots |
| `canopy index errors` | Show parse errors from indexing |
| `canopy index coverage` | Report parser gaps and missing parse receipts. `--strict` provides a CI gate |
| `canopy index validate` | Validate index integrity |
| `canopy index export` | Export index to portable `.canopyindex` file for federation |
| `canopy index import` | Load and summarize exported indexes |

### Search — Find symbols, references, and patterns

| Command | Description |
|---------|-------------|
| `canopy search grep` | Structural selector queries (e.g. `function_definition[name=/^Test/]`) |
| `canopy search refs` | Find references by symbol name or regex |
| `canopy search query` | Raw tree-sitter S-expression queries |
| `canopy search scope` | Resolve lexical scope at file + line, including Rust, Java, and C++ bindings |
| `canopy search context` | Pack focused context for agent token budgets. Bundle mode reports parser health; `--concept` enables concept-aware packing |
| `canopy search symbols` | Search symbols by pattern |
| `canopy search outline <file>` | Live symbol outline without an index: bounded pages, line ranges, owners, source identity, and explicit coverage diagnostics. Use `--json`, `--limit`, and `--cursor` |
| `canopy search imports` | Analyze import patterns |

### Graph — Call graph, dependency, and coverage analysis

| Command | Description |
|---------|-------------|
| `canopy graph calls` | Traverse call graph edges from matching roots |
| `canopy graph dead` | List callable definitions with zero incoming references |
| `canopy graph deps` | Import dependency graph with cycle detection (`--cycles`) |
| `canopy graph bridge` | Map cross-component dependency bridges |
| `canopy graph impact` | Blast radius via reverse call graph |
| `canopy graph testmap` | Map test functions to implementations |
| `canopy graph fanin` | Rank functions by incoming call count |
| `canopy graph unresolved` | Show unresolved call references |
| `canopy graph drift` | Compare dependency graph between two git refs |
| `canopy graph services` | Repo-to-repo dependency map from federated indexes |

### Analyze — Quality, complexity, security, and governance

| Command | Description |
|---------|-------------|
| `canopy analyze check` | CI quality gate with configurable thresholds. `--base` for diff-aware PR filtering. `--format sarif` for GitHub Advanced Security |
| `canopy analyze boundaries` | Module boundary enforcement from `.canopyboundaries`. `--format sarif` |
| `canopy analyze complexity` | Per-function cyclomatic, cognitive, nesting, fan-in/out metrics |
| `canopy analyze hotspot` | Code hotspots from git churn + complexity + centrality |
| `canopy analyze lint` | Structural lint with built-in rules, query patterns, and secrets detection. `--format sarif` |
| `canopy analyze capa` | Capability detection with MITRE ATT&CK mapping |
| `canopy analyze reachability` | Supply chain analysis: does package X reach capability Y? |
| `canopy analyze licenses` | Dependency license detection with SPDX matching and deny rules |
| `canopy analyze similarity` | Find similar functions between codebases |
| `canopy analyze duplication` | Detect code duplication |
| `canopy analyze report` | Confidence-aware summary: parser health, complexity, architecture, security, dead code, hotspots. `--by-team` for CODEOWNERS breakdown |
| `canopy analyze review` | Confidence-aware PR review: parser health, complexity delta, boundary violations, new capabilities, blast radius |
| `canopy analyze trends` | Track quality metrics over time (`record` / `show`) |

### Transform — Code transformations and output generation

| Command | Description |
|---------|-------------|
| `canopy transform refactor` | AST-aware declaration renames with cross-package callsite updates |
| `canopy transform chunk` | AST-boundary chunks for RAG/indexing. `--format embeddings` for vector DB |
| `canopy transform sbom` | CycloneDX 1.5 SBOM with optional capability enrichment |
| `canopy transform yara` | Generate YARA rules from structural analysis |
| `canopy transform normalize` | Normalize decompiler output |

### Other

| Command | Description |
|---------|-------------|
| `canopy init` | Guided project setup: generates `.canopyignore`, `.canopygenerated`, `.canopyboundaries` |
| `canopy init ci` | Generate GitHub Actions workflow for CI quality checks |
| `canopy mcp` | MCP stdio server exposing 30+ tools to AI agents (Claude, Cursor, VS Code) |

## Configuration Files

| File | Purpose |
|------|---------|
| `.canopyignore` | Gitignore-style patterns to exclude files from indexing |
| `.canopygenerated` | Declare generated file patterns with named generators |
| `.canopyboundaries` | Module boundary rules (allow/deny import relationships) |
| `.canopylint` | Lint thresholds, scoped overrides, package-level rules, ignore rules, license deny rules |

### `.canopyboundaries` example

```
# pkg/model has no internal dependencies
module pkg/model      allow -

# pkg/index can only import these packages
module pkg/index      allow pkg/model, pkg/lang, pkg/generated

# internal packages can use any pkg but not cross-import
module internal/*     allow pkg/*
module internal/*     deny  internal/*
```

### `.canopylint` example

```
# Override default thresholds
cyclomatic > 35 -> warn "function too complex"
cognitive > 60  -> warn "hard to reason about"

# Scoped rules
fan_out > 10 in pkg/* -> warn "high fan-out"

# Package-level rules
package import_depth > 5 -> error "dependency chain too deep"
package exported_symbols > 50 in pkg/* -> warn "API surface too large"
package no_import_cycles -> error "import cycle detected"

# Ignore specific functions
ignore cyclomatic in generated/

# License enforcement
license deny GPL-3.0, AGPL-3.0 -> error "copyleft license not permitted"
```

## Global Flags

| Flag | Description |
|------|-------------|
| `--include-generated` | Include generated files in output (excluded by default) |
| `--generator <name>` | Filter to specific generator (e.g. `protobuf`, `human`) |
| `--federation <dir>` | Directory of `.canopyindex` files for cross-repo analysis |

## Multi-Repo Federation

Analyze across multiple repositories without a central server:

```bash
# In each repo's CI:
canopy index build . && canopy index export -o myrepo.canopyindex

# Collect all .canopyindex files, then:
canopy graph services --federation ./indexes/
canopy search refs "AuthService" --federation ./indexes/
canopy graph dead --federation ./indexes/
```

## CI Integration

Generate a GitHub Actions workflow:

```bash
canopy init ci
```

This creates `.github/workflows/canopy-check.yml` that runs quality checks on PRs with SARIF upload for inline annotations.

Manual SARIF integration:

```bash
canopy analyze check --base origin/main --format sarif > results.sarif
```

Track metrics over time:

```bash
canopy analyze trends record    # append current metrics to .canopy/trends.jsonl
canopy analyze trends show      # display trend summary with deltas
```

## MCP Server

The MCP stdio server exposes 30+ structural analysis tools to AI agents via JSON-RPC.

```bash
canopy mcp --root /path/to/repo
canopy mcp --root /path/to/repo --allow-writes  # enable refactoring tools
```

### Client setup

**Claude Desktop / Claude Code / Cursor / VS Code:**

```json
{
  "mcpServers": {
    "canopy": {
      "command": "canopy",
      "args": ["mcp", "--root", "/path/to/repo"]
    }
  }
}
```

### Key MCP tools

| Tool | Description |
|------|-------------|
| `gts_guardrails` | File-level advisory: generated status, complexity, fan-in warnings. Call before editing |
| `gts_review` | Aggregated PR review for changed files |
| `gts_reachability` | Supply chain capability analysis |
| `gts_boundaries` | Module boundary enforcement |
| `gts_report` | Executive summary of all analyses |
| `gts_callgraph` | Call graph traversal |
| `gts_dead` | Dead code detection |
| `gts_impact` | Blast radius computation |
| `gts_context` | Token-budgeted context packing with parser health on task-conditioned bundles |
| `gts_grep` | Structural selector search |
| `gts_coverage` | Parser gaps, stopped parses, recovery receipts, and unknown coverage |

## Selector Syntax

Used by `canopy search grep` and `gts_grep`:

```
<kind>[filter1,filter2,...]
```

**Examples:**
- `function_definition[name=/^Test/]`
- `method_definition[receiver=/Service/,signature=/Serve/]`
- `*[file=/handlers\/.go$/,start>=20,end<=200]`

**Filters:** `name`, `signature`, `receiver`, `file` (regex); `start`, `end`, `line` (numeric comparisons).

## Language Support

206+ languages via gotreesitter grammars including Go, Python, JavaScript/TypeScript, Java, C/C++, Rust, C#, Ruby, PHP, Swift, Kotlin, Scala, SQL, HTML/CSS, YAML, JSON, Terraform, Dockerfile, and many more.

**Scope resolution** (symbol-in-scope at file+line): Go, Python, TypeScript.

## Go Packages

- `m31labs.dev/canopy/pkg/facts`: Compiled syntax-fact extraction (`FactProgram`, `ExtractDefinitionSpans`, `ExtractCalls`, `ExtractHeritage`, `EnclosingDefinition`, `ExtractImports*`) and grammar-owned rule tables (`DeclarationRules`, `SignatureRules`, `CallArgumentRules`), moved here from `github.com/odvcencio/gotreesitter`.

### Member references

Opt in with `FactMemberReferences` for JavaScript, TypeScript and TSX.
`FactSet.MemberReferences` reports named member expressions in preorder, with
the outer link first. For `a.b.c = x`, it reports the write to `c` on `a.b`
before the access to `b` on `a`. Each `MemberRef` records the direct syntactic
context in `Kind` and UTF-8 byte ranges for the expression, receiver and name.

The selection includes value expressions such as `typeof a.b`. It excludes
JSX element names (`<Foo.Bar />`), qualified TypeScript names in type positions
(`nested_type_identifier`), `new.target`, computed subscripts and destructuring
keys. `FactAll` keeps its original output.

### Type expressions

Opt in with `FactTypeExpressions` for TypeScript and TSX. Each entry in
`FactSet.TypeExpressions` contains the node kind, UTF-8 byte range, optional
name range and ordered direct operands. Match an operand's range to another
entry's range to follow nested expressions in the same file.

For `type View<K> = Filter<ns.Job, "run" | K>`, the alias points to the
application of `Filter`. Its second argument points to a union with two
operands. The literal has a `StringValue` of `"run"` and the identifier
`K` retains its kind and range. Escaped strings keep their ranges without
a decoded value. Parenthesized types and type annotations each expose their
enclosed type. Check `Incomplete` for syntax recovery.

Extraction preserves syntax without resolving names or evaluating types.
`FactAll` keeps its original output.

### Declaration facts

For JavaScript, TypeScript and TSX, each name in an object or array binding
pattern gets its own name range and shares the declarator range. For example,
`const { x: [first = fallback], ...rest } = input` declares `first` and `rest`.
An annotation on the whole pattern leaves each binding's `Type` empty and
its type offsets zero.

To include fields in Go types such as `[]struct { X int }{}`, enable anonymous
containers before passing the rules to `facts.WithDeclarationRules`.

```go
rules := facts.DeclarationRules(*grammars.DetectLanguage("main.go"))
for i := range rules {
    if rules[i].Kind == "field" {
        rules[i].AllowAnonymousContainer = true
    }
}
```

Named owners keep their existing names and ranges. When no named owner matches,
`Container` stays empty and `ContainerStartByte` and `ContainerEndByte` cover
the enclosing struct type. Use the file and this range to distinguish fields
in different anonymous types.

## License

See [LICENSE](LICENSE) for details.
