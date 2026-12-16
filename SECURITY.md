# Security Policy

## Supported Versions

Security fixes are backported to the latest minor release line of Canopy:

| Version | Supported |
| ------- | --------- |
| 0.19.x  | Yes       |
| < 0.19  | No        |

## Reporting a Vulnerability

Please report security vulnerabilities privately via GitHub Security Advisories
for `odvcencio/canopy` rather than opening a public issue. Include:

- Affected command, package, or MCP tool
- Minimal reproduction steps or input file
- Impact assessment (e.g., path traversal, parser DoS, corrupted index handling)

We aim to acknowledge reports within 48 hours and provide a remediation plan or
patch promptly.

## Security Architecture Invariants

- **Bounded Indexing & Parsing**: Canopy enforces memory limits, bounded worker
  pools, ignored-directory pruning, and safe `os.Root` workspace reads.
- **Untrusted Binary Index Validation**: `CTQV` vector indexes (`pkg/vectorindex`)
  and `.canopyindex` caches verify magic headers, SHA-256 checksums, dimensions,
  and bounds before decoding.
- **No Arbitrary Code Execution**: Structural indexing, query, lint, similarity,
  and semantic search operate purely on ASTs and static artifacts without
  executing target repository code.
