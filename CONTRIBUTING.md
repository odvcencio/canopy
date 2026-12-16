# Contributing to Canopy

Thank you for contributing to Canopy.

## Development Checks

Run the local verification suite before opening a pull request:

```bash
gofmt -l .
go mod tidy && git diff --exit-code go.mod go.sum
go vet ./...
go test ./...
go test -race ./...
```

Verify cross-platform static builds when modifying OS-level or filesystem code:

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/canopy ./cmd/canopyls
GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build ./cmd/canopy ./cmd/canopyls
```

## Pull Requests

- Keep changes focused, deterministic, and race-clean.
- Include unit or golden tests covering new behaviors and edge cases.
- Update `CHANGELOG.md` for user-visible features, CLI flags, or MCP tools.
