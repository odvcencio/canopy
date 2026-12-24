# Changelog

All notable changes to this project are documented in this file.

## [Unreleased]

## [0.20.0] - 2026-12-23

`pkg/facts` takes over the code facts that gotreesitter no longer has since v1.0.0-rc.3: `FactProgram`,
`ExtractDefinitionSpans`, `ExtractCalls`, `ExtractHeritage`, `ExtractImports` and their types. To move, change the
import path and the package name.

### Added
- New commands: `canopy index watch` rebuilds the index when files change, `canopy index coverage` reports parser gaps, `canopy graph trace` finds the shortest call path between two symbols, and `canopy analyze policy` evaluates policy gates for cycles, boundaries, capabilities and coverage.
- New MCP tools: `gts_batch_symbols`, `gts_context_for_change`, `gts_coverage`, `gts_explain_path`, `gts_policy_check` and `gts_test_selection`.
- `canopyls` can run as a daemon for a workspace. Its clients start it when they need it.
- `pkg/facts` adds opt-in `FactTypeExpressions` for TypeScript and TSX aliases, generic type arguments, union branches, parenthesized types and type annotations.
- `pkg/facts`: `FactHeritage` and `ExtractHeritage` now extract Kotlin class/interface/enum/object inheritance (`delegation_specifiers`: constructor invocations, user types, and `by` delegations) and expose clean qualified `ParentName`, `ParentNameStartByte`, and `ParentNameEndByte` fields across all supported languages (`gotreesitter#2103`).
- `pkg/scope` & `pkg/facts`: wired cached `FactProgram` (`FactHeritage | FactImports`) and compiled `.scm` rules into `BuildFileScope`/`BuildFromIndex`, added `pkg/scope/rules/kotlin.scm` and Java `super_interfaces`/`enum_declaration` captures, and normalized generic/qualified/annotated supertypes in `lookupType`.
- `cmd/canopy` & `internal/mcp`: added golden JSON schema contract tests for all six `hypha analyze` commands (`impact`, `calls`, `dead`, `refs`, `hotspot`, `review`), added `warnings` (when degradation occurs) to `reviewReport`, added `limit`/`truncated` support to `gts_refs` and `gts_dead`, exposed `ToolAnnotations` and `gts_semantic_search` alias, and validated unknown MCP tool arguments against declared schemas.
- `pkg/contextbundle`: injected focus/changed-path/failure-evidence query terms, weighted semantic field matching with bounded body snippets via a per-build `sourceCache`, tie-aware fan-in percentiles, calibrated PPR proximity scoring, precomputed variant digests, and utility-per-token budget downgrading with floor-overflow reporting.
- `pkg/xref`: added `WalkWithDepth` for depth-aware callgraph traversal.

### Changed
- Context bundles are rendered as Markdown without the LX dependency. Token estimates and formatting can differ.
- Upgraded `gotreesitter` to `v1.0.0-rc.2.0.20261216030010-688b8b00754d` (owned Python grammar with PEP 696 `default_type_parameter` and C-parity query analysis).
- `internal/federation`: upgraded federated semantic search from raw `Index.Search` to `HybridSearch` (BM25 + TurboQuant RRF) with in-memory per-repo index caching.

### Fixed
- Index paths and vector companion paths that lead out of the index root are refused, so that a crafted index cannot read files outside it.
- `pkg/vectorindex` & `internal/federation`: fixed double `.canopyvectors` cache extensions, made `boundedText` UTF-8 rune-safe, indexed inter-symbol gap chunks, and bounded `LoadFile` gzip decompression at 256 MiB.
- `pkg/complexity`, `pkg/smells`, `pkg/similarity`: excluded nested callable interiors from enclosing complexity metrics and computed summary stats before `MinCyclomatic`/`Top` filtering; bounds-checked `Definitions` in unstable-dependency detection, normalized Windows separators in `packageFromPath`, made feature-envy tie sorting deterministic, and restricted shotgun surgery to callables; rejected invalid `CompareWithMode` thresholds, allowed distinct-span same-name overloads, and precomputed B-side n-grams once in `turboquant`.
- `pkg/index`, `pkg/xref`, `pkg/risk`, `pkg/hotspot`, `pkg/boundaries`, `pkg/generated`, `pkg/testmap`: returned defensive copies from `DefaultSkipDirs`, cloned reused `FileSummary` entries, consulted ignore negations before dot-skipping, synchronized `readyByLang`, called `tmp.Sync()` before cache rename, removed discarded xref pass & indexed `FindDefinitions` with cursor-based BFS; normalized git-root churn keys & rename paths cleanly in `risk`/`hotspot`, implemented ordered `**` glob segment matching in `boundaries`/`generated` with violation deduplication, and replaced substring `"test"` filename detection in `testmap` with boundary-aware matching.
- `pkg/lsp` & `cmd/canopy`: recovered malformed LSP frames with JSON-RPC `-32700`, enforced post-shutdown `-32600` until `exit`, percent-decoded URIs and enforced path-separator boundary checks in `relativeTo`, made `symbolNameAtPosition` column-aware, propagated `streamCallgraphJSON` write errors, and deduplicated files in multi-target `dead` scans.
- `pkg/facts`: JavaScript, TypeScript and TSX declarations now include destructured bindings through `DeclarationRule.NamePaths`. Go callers can enable `DeclarationRule.AllowAnonymousContainer` to retain the enclosing type range for fields in anonymous structs.
- `pkg/facts`: opt-in `FactMemberReferences` reports named JavaScript, TypeScript and TSX member accesses, their receiver and property spans, and direct syntactic roles. `FactKind` now uses `uint16` to accommodate the new flag. Existing flags keep their values.
- `pkg/facts`: ported `FactProgram`, syntax-fact extractors (`ExtractDefinitionSpans`, `ExtractCalls`, `ExtractHeritage`, `EnclosingDefinition`, `ExtractImports*`), and grammar-owned rule tables (`DeclarationRules`, `SignatureRules`, `CallArgumentRules`) from `github.com/odvcencio/gotreesitter` using its public AST/field APIs.
- `pkg/socket` & `pkg/sarif`: hardened Unix socket placement under per-user runtime/cache dir (`0o700` dir / `0o600` socket), `sync.Once` `Stop()`, mutex-guarded handler registration, panic recovery, scanner error checking, nil-logger safety, and SARIF zero-value/empty-array validation.
- `pkg/refactor`: made edits atomic (same-dir temp + rename preserving existing file mode) with root-containment path traversal checks.
- `internal/deps`, `pkg/capa`, `internal/reachability`, `pkg/roots`: fixed cycle DFS slice aliasing & repeated-min canonical keys, guarded nil indexes and out-of-span function attribution with deterministic sorting, enforced `AllAPIs` conjunction semantics in reachability, and mutex-guarded `roots.Analyzer.fileCache` with deterministic reason selection.
- Dependencies: upgraded `brotli`, `klauspost/compress`, `golang.org/x/net`, and `xuri/excelize/v2` to remediate transitive `govulncheck` CVEs.

## v0.19.0

- Updated the parser to the gotreesitter 1.0 RC3 development snapshot.
- Added TurboQuant semantic indexing with CTQV persistence, incremental vector updates, hybrid reciprocal rank fusion (RRF), and MCP caching.
- Added TurboQuant-based function similarity and cross-repository clone detection.
- Improved context bundles with personalized PageRank and semantic scoring.
- Added native Graft entity blame, file churn, and optional declaration-level semantic drift in hotspot reports.
- Added federated semantic search across CTQV companions and in-memory repository indexes.

### Changed
- Upgraded `gotreesitter` to `v0.45.0`.
- The CLI now defaults to a 1 GiB Go soft memory limit, while index builds default to two concurrent parser workers and garbage collection every 32 parsed files. Existing `GOMEMLIMIT`, `GTS_MAX_CONCURRENT`, and `CANOPY_INDEX_GC_EVERY` overrides remain authoritative.
- `analyze check` and `analyze review` now report long phases and stop after 4 minutes and 45 seconds.
- Diff-aware analysis builds a changed-only snapshot when no valid index exists.
  It reports the index scope in text and JSON output.

### Fixed
- CLI and MCP searches now refresh stale auto-discovered indexes after source edits, deletions, or additions.
- `index validate` now detects added source files and returns status 2 for stale JSON reports.
- Large full-index runs no longer rely on host CPU count and optional GC tuning for memory containment.
- Minified JavaScript bundles are now classified before structural parsing.
- Complexity analysis now reuses source spans and processes files in parallel.
- Review analysis now reuses one cross-reference graph.
- Analysis cancellation now reaches fresh index builds.

## [0.18.0] - 2026-06-02

### Changed
- Upgraded `gotreesitter` to `v0.20.0`, including the current GLR parser core.

## [0.17.0] - 2026-05-25

### Changed
- Migrated the public Go module and install path to `m31labs.dev/canopy`.

## [0.16.2] - 2026-05-24

Patch release updating Canopy to the latest gotreesitter runtime.

### Changed
- Upgraded `gotreesitter` to `v0.19.1`, bringing the latest pure-Go parser, query, compatibility, and grammar fixes into Canopy indexing and structural analysis.

## [0.16.1] - 2026-05-07

Patch release for safer large-repo indexing and agent onboarding.

### Added
- The README now links to the canonical M31 Labs `using-canopy` agent skill.

### Changed
- Upgraded `gotreesitter` to `v0.15.1`, carrying the arena, retry, query predicate, and GLR cache fixes from the current v0.15 patch line.

### Performance
- Index walks now use `ParsePolicy.ShouldSkipDir` for full `.canopyignore` and hidden-directory pruning before descent, not just basename-only skip lists.
- Direct full-file tree-sitter parses now use gotreesitter's concurrency-safe `ParserPool`, keeping parser state scrubbing and arena-reference release aligned with gateway indexing.

## [0.16.0] - 2026-04-17

Safer, faster self-indexing release focused on memory-bounded repository walks,
lower parser waste, and sharper call graph disambiguation for agents.

### Added
- **`.canopyignore` directory pruning** — literal directory ignore patterns are now passed into the gotreesitter walk policy so ignored trees are skipped before file discovery and parsing.
- **`CANOPY_INDEX_GC_EVERY`** — optional index-build tuning knob that forces a garbage collection after every N parsed files for constrained containers and large mixed-language repositories.
- **`canopy graph calls --file`** and MCP `gts_callgraph.file` — restrict ambiguous call graph roots to a source file without relying on broad name matches.
- **File-qualified call graph roots** — `path/to/file.go:Name` and `path/to/file.go#Name` resolve directly to definitions in that file.

### Changed
- Upgraded `gotreesitter` to `v0.15.0`, including `ParsePolicy.ShouldSkipDir`, GLR cache improvements, parser-result compatibility cleanup, and the latest grammar/parity fixes.
- `index build` now rejects unsupported or tagless grammars before invoking the gateway parse, avoiding AST work that can only become a "no tags query" error.
- The index builder was split into focused target resolution, walk-policy, reuse, and result-consumption helpers to keep the hot path easier to profile and tune.
- Single-file indexing now loads `.canopyignore` and `.graftignore` from the parent directory instead of looking beside the file path itself.

### Fixed
- Recursive ignore patterns with `**` now match correctly across path segments.
- Incremental reuse paths now apply the same hidden-directory and ignore filters as freshly walked files.
- Call graph definition lookup can distinguish same-named functions by file, package, and kind.

### Performance
- Self-indexing canopy now skips ignored directories before descent and avoids parsing files from languages that cannot emit structural tags.
- Large repository sweeps can be run with explicit GC cadence when RSS matters more than raw throughput.

## [0.14.0] - 2026-04-01

Enterprise-grade structural analysis. Six feature phases adding architecture governance, security intelligence, CI/CD integration, multi-repo federation, AI agent enhancement, and executive reporting.

### Added

#### Architecture Governance (Phase 1)
- **`gts analyze boundaries`** — enforce module boundary rules from `.gtsboundaries` config. Supports allow/deny rules with glob patterns, diff-aware `--base` filtering, SARIF output, and MCP tool `gts_boundaries`.
- **`.gtsboundaries` config file** — line-oriented DSL for declaring allowed import relationships between modules.
- **`gts graph drift`** — compare dependency graphs between two git refs via temporary worktrees. Reports added/removed imports and new cycles. MCP tool `gts_drift`.
- **`.gtslint` scoped overrides** — `fan_out > 10 in pkg/* -> warn "high fan-out"` applies rules only to matching paths.
- **`.gtslint` package-level rules** — `package import_depth > 5 -> error "too deep"`, `package exported_symbols > 50 in pkg/*`, `package no_import_cycles`. New evaluation pathway for package-granularity metrics.
- **`.gtslint` config loading in `check` and `lint`** — both commands now load `.gtslint` and apply threshold overrides and ignore rules. CLI flags take precedence when explicitly set.

#### Security & Compliance (Phase 2)
- **`gts analyze reachability`** — supply chain analysis answering "does package X transitively reach capability Y?" via xref call graph traversal. Filterable by capability category and MITRE ATT&CK technique. MCP tool `gts_reachability`.
- **Secrets-in-AST detection** — built-in tree-sitter query patterns for Go, JS/TS, and Python that detect hardcoded secrets (password, token, api_key, etc. assigned to string literals). Ships as default lint rules.
- **`gts transform sbom`** — CycloneDX 1.5 SBOM generation from structural index. Resolves versions from `go.mod`, `package.json`, `requirements.txt`. Optional capability enrichment via `--include-capabilities`. MCP tool `gts_sbom`.
- **`gts analyze licenses`** — dependency license detection via manifest scanning and vendored LICENSE file header matching. 11 SPDX patterns (MIT, Apache-2.0, GPL, BSD, etc.). Configurable deny list via `.gtslint` (`license deny GPL-3.0 -> error "copyleft"`). MCP tool `gts_licenses`.

#### CI/CD Integration (Phase 3)
- **`pkg/sarif`** — SARIF 2.1.0 encoder for GitHub Advanced Security integration. No external dependencies.
- **`--format sarif`** on `analyze check`, `analyze boundaries`, `analyze lint` — upload results directly to GitHub code scanning.
- **`--format` flag migration** — new commands use `--format text|json|sarif`. Existing `--json` flag preserved as backward-compatible alias.
- **`gts init`** — guided project setup: detects languages, generates `.gtsignore`, `.gtsgenerated`, `.gtsboundaries` skeletons. `gts init ci` generates `.github/workflows/gts-check.yml` for GitHub Actions.
- **`gts analyze trends record`** — append quality metrics snapshot to `.gts/trends.jsonl` (cyclomatic max, cognitive max, violations, function/file counts).
- **`gts analyze trends show`** — display metric trends with percentage deltas. Supports `--since` date filtering and `--json` output.

#### Multi-Repo Federation (Phase 4)
- **`gts index export`** — export structural index to portable gzipped `.gtsindex` file with repo metadata (URL, commit SHA, timestamp). Auto-detects git remote and HEAD.
- **`gts index import`** — load and summarize exported indexes.
- **`--federation <dir>` global flag** — point at a directory of `.gtsindex` files to enable cross-repo analysis on federation-safe commands.
- **`internal/federation`** — index merging with repo-prefixed paths, module detection, service graph construction.
- **`gts graph services`** — build repo-to-repo dependency graph from federated indexes. Supports `--dot` for Graphviz output. MCP tool `gts_services`.

#### AI Agent Enhancement (Phase 5)
- **`gts_guardrails` MCP tool** — file-level advisory for agents: generated status, boundary module, complexity scores, hotspot flag, fan-in warnings. Agents call this before editing files.
- **`--concept` flag on `search context`** — concept-aware context packing. Searches symbol names and paths for a concept, traces call chains, packs results within token budget.
- **`gts analyze review`** — aggregated PR review report: complexity delta, boundary violations, new capabilities, blast radius for changed files. MCP tool `gts_review`.
- **`--format embeddings` on `transform chunk`** — RAG-optimized JSONL output with metadata (file, language, symbols, complexity) per chunk for vector DB ingestion.

#### Reporting & Developer Experience (Phase 6)
- **`gts analyze report`** — executive summary aggregating all analyses: codebase overview, complexity distribution, architecture health, security posture, dead code, hotspots. Supports `--format markdown|json`, `--compare <ref>` for delta reporting, `--by-team` for CODEOWNERS-based team breakdown. MCP tool `gts_report`.

### Summary

| Category | Count |
|----------|-------|
| New commands | 12 |
| New MCP tools | 9 |
| New packages | 4 (`pkg/sarif`, `pkg/boundaries`, `internal/reachability`, `internal/federation`) |
| New config files | `.gtsboundaries` |
| Extended config | `.gtslint` (scoped rules, package rules, license rules) |
| New global flags | `--federation`, `--format` |
| New external dependencies | 0 |

## [0.13.1] - 2026-04-01

### Changed
- **Codebase passes its own quality gate.** Refactored all functions that exceeded complexity thresholds: `newIndexBuildCmd` (cyc 55→38), `BuildPathIncrementalWithOptions` (cyc 51→36, cog 81→65), `renameDeclarationsTreeSitter` (cog 107→78), `newQueryCmd` (cog 85→52), `Tools` (379→70 lines). Max cyclomatic dropped from 55 to 38, max cognitive from 107 to 78.
- Split `internal/mcp/service.go` `Tools()` into domain-grouped helpers: `searchTools()`, `graphTools()`, `analyzeTools()`, `transformTools()`.

## [0.13.0] - 2026-04-01

### Added
- **`gts analyze check`** — CI quality gate command. Runs configurable checks (max cyclomatic, cognitive, lines, generated ratio) and exits non-zero on violations. Supports `--json` output.
- **`gts analyze check --base <ref>`** — diff-aware PR gate. Only reports violations on files changed since the base ref. Use in CI with `--base origin/main` to catch regressions without noise from existing code.
- **`gts graph deps --cycles`** — import cycle detection via DFS with rotational deduplication.
- **MCP `gts_check` tool** — quality gate accessible to AI agents with `base`, `max_cyclomatic`, `max_cognitive`, `max_lines`, `max_generated_pct` parameters.
- **MCP `cycles_only` parameter** on `gts_deps` tool for cycle-focused analysis.

### Fixed
- **Cache invalidation no longer forces 84-second rebuilds.** Old caches without `ConfigHashes` are used (with a suggestion to rebuild) instead of triggering a full re-index on every command.
- **`index build` now uses workspace ignores.** Previously used `NewBuilder()` directly, missing `.gtsignore`/`.gtsgenerated` config and generated file detection.
- **`matchGlob` handles multiple `**` segments.** Patterns like `src/**/gen/**/*.pb.go` now work correctly instead of silently failing.
- **`extractHeader` has bounded preamble scan.** Prevents unbounded scanning on files with thousands of license header lines.
- **`dead` command respects `--generator` flag.** Previously only honored `--include-generated`.
- **Removed false-positive-prone patterns:** `*_string.go` (stringer) and `sqlalchemy-alembic` (`Revision ID:`) removed from built-in registry. Both relied on overly broad matching.
- **`NewDetector` panics on invalid registry regexps** instead of silently continuing.
- **`DefaultSkipDirs` no longer allocates on every call.**
- **`inferKind` unused parameter removed.**

### Performance
- Cached index stats: **24ms** (was 84s due to unnecessary rebuild).
- Cached complexity analysis: **1.5s** (was 84s).
- `gts analyze check`: **~2s** with cached index — viable for CI on every commit.

## [0.12.0] - 2026-03-31

### Added
- **Generated file detection** — new `pkg/generated` package with 3-phase detector (user config > filename patterns > header markers) and 40+ built-in signatures across Go, Python, JS/TS, Java/Kotlin, Rust, C/C++, Ruby, C#/.NET, and Swift.
- **`.gtsgenerated` config file** — workspace-level config for declaring generated file patterns with named generators. Supports `@scan-depth` directive.
- **`--include-generated` flag** — global CLI flag to include generated files in analysis output (excluded by default).
- **`--generator` flag** — global CLI flag to filter any command by generator name (e.g. `--generator protobuf`, `--generator human`).
- **Per-generator statistics** — `gts index stats` now shows a `generators:` breakdown with file and symbol counts per generator.
- **`[gen:X]` tags** — file listings, search results, and graph output tag generated files with their generator name.
- **MCP integration** — `include_generated` and `generator` parameters on all 23 MCP tool schemas.
- **Fast regex extraction** — large generated files (>100KB) use fast regex-based symbol extraction instead of tree-sitter parsing. Reduces protobuf indexing from 88 minutes to under 1 second.
- **Auto-skip dependency dirs** — 12 well-known dirs (node_modules, vendor, .venv, target, etc.) skipped during walk.
- **Cache invalidation** — SHA-256 hashes of config files stored in index; stale caches auto-rebuild when config changes.
- **Preamble-aware scanning** — header marker detection skips license/copyright boilerplate and scans 40 lines (up from 20).

### Changed
- **Parallel parsing** — removed `MaxConcurrent=1` bottleneck; indexing now uses `GOMAXPROCS` concurrency with lazy grammar loading for OOM safety.
- **Index schema version** bumped to `0.2.0` for `ConfigHashes` support. Old cached indexes auto-rebuild.
- Upgraded `gotreesitter` to `v0.13.0` (adds `SkipTreeParse` gateway hook).

### Performance
- Arbiter repo (234 files, 5 languages): now indexes in 36 seconds (was: would not finish).
- Arbiter protobuf dir (4 files, 257KB largest): 0.65 seconds (was: 88 minutes).
