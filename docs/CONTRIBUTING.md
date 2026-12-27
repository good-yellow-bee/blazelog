# Contributing Guide

How to set up a development environment and contribute code.

---

## Development Setup

### Prerequisites

| Tool | Version | Installation |
|------|---------|--------------|
| Go | 1.27.5+ (see `go.mod`) | [golang.org](https://golang.org/dl/) |
| C compiler | - | gcc or clang, for SQLite |
| OpenSSL development files | 3.x | `libssl-dev`, or `openssl@3` from Homebrew |
| Node.js | 20 (used by CI) | For the browser tests in `e2e/` |
| Docker | - | For ClickHouse and the [test bench](../test/bench/README.md) |
| Make | - | Build automation |

### Clone and Build

```bash
# Clone repository
git clone https://github.com/good-yellow-bee/blazelog.git
cd blazelog

# Download dependencies
make deps

# Build all binaries
make build

# Run tests
make test
```

### Development Tools

`make` installs every build tool it needs into `.tools/`. The versions are pinned in `tools.mk`, and CI uses the same file.

- `make generate`: regenerate the committed protobuf, templ and CSS files
- `make generate-check`, `make lint`, `make gosec`, `make vulncheck`: the checks CI runs
- `BLAZELOG_TEST_CLICKHOUSE=localhost:9000 make test-integration`: ClickHouse tests (needs a `blazelog_test` database)

To move to another Go version, change `go.mod` and both Dockerfiles; `make check-versions` compares them.

---

## Project Structure

| Folder | Content |
|--------|---------|
| `cmd/` | Main packages: `agent`, `server`, `blazectl` (built as `blazelog`) |
| `internal/` | The code, see [Packages](ARCHITECTURE.md#packages) |
| `pkg/config/` | Version, check for unknown settings |
| `proto/` | Protobuf definitions |
| `web/static/css/` | Source of the CSS; the built file is in `internal/web/static/css/` |
| `configs/` | Example settings |
| `deployments/` | Docker Compose, systemd |
| `docs/` | Documentation |
| `scripts/` | Helper scripts |
| `test/bench/` | [Test bench](../test/bench/README.md) and captured log samples |
| `e2e/` | Browser tests (Playwright) |

---

## Make Commands

```bash
# Building
make build              # Build all binaries
make build-agent        # Build agent only
make build-server       # Build server only
make build-cli          # Build CLI only

# Testing
make test               # Run all tests
make test-coverage      # Run all tests, write coverage.html

# Code Quality
make fmt                # Format all code, also files you did not change
make lint               # Run go vet and golangci-lint, reports older problems too

# Proto Generation
make proto              # Check proto files, generate Go code
make proto-clean        # Clean generated files

# Web Development
make templ-generate     # Generate from .templ files
make web-build          # Build Tailwind CSS
make dev-web            # Watch mode for web dev

# Cleanup
make clean              # Remove build artifacts
make tidy               # Tidy go.mod
```

`make help` lists all targets.

---

## Development Workflow

### Running Locally

See [Development](DEPLOYMENT.md#development) in the deployment guide: secrets, a local ClickHouse and one start script.

### Web Development

These rebuild pages and CSS when a file changes. Both are part of the server program, so start the server again to see the change:

```bash
# Terminal 1: Watch Templ files
make templ-watch

# Terminal 2: Watch Tailwind CSS
make web-watch

# Terminal 3: Run server
go run ./cmd/server --config configs/server-local.yaml
```

---

## Adding Features

### Adding a Log Parser

A format for one installation needs no code, see [custom formats](guides/log-formats/custom.md). For a built-in one:

1. Write the parser in `internal/parser/`. It implements `Parser`, or `MultiLineParser` for entries over several lines (both in `parser.go`), and returns `ErrInvalidFormat` for lines it does not know. `shopware.go` and `nginx_error.go` are examples.
2. Add it to the list `builtin` in `internal/parser/init.go`. The order matters for auto-detection.
3. For a new type, add it to `internal/models/log.go`, to `LogType` in `proto/blazelog/v1/common.proto` (then `make proto`), to `ToProtoLogType` in `internal/agent/converter.go` and to `typeToString` in `internal/server/processor.go`. Otherwise its entries are stored as `unknown`.
4. Add tests, and [captured samples](../test/bench/samples/README.md) of real log lines.
5. Describe the format in `docs/guides/log-formats/`.

### Adding API Endpoints

1. Add the handler to the package of its topic in `internal/api/`.
2. Add the route in `internal/api/router.go`, in the group with the right role.
3. Update `docs/api/openapi.yaml`.
4. Add tests.

---

## Code Style

### Go Style

- Follow [Effective Go](https://golang.org/doc/effective_go)
- Run `gofmt -w` on the files you changed before committing
- Add doc comments for exported functions
- Keep functions focused and testable

### Error Handling

```go
// Good: Wrap errors with context
if err != nil {
    return fmt.Errorf("failed to parse log: %w", err)
}

// Bad: Lose error context
if err != nil {
    return errors.New("parse failed")
}
```

### Testing

```go
// Table-driven tests
func TestParser(t *testing.T) {
    tests := []struct {
        name    string
        input   string
        want    *LogEntry
        wantErr bool
    }{
        {"valid line", "...", &LogEntry{...}, false},
        {"invalid line", "...", nil, true},
    }

    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            got, err := parser.Parse(tt.input)
            if (err != nil) != tt.wantErr {
                t.Errorf("Parse() error = %v, wantErr %v", err, tt.wantErr)
            }
            // Compare got and want...
        })
    }
}
```

---

## Pull Request Process

### Before Submitting

1. **Run tests**: `make test`
2. **Run linter** as CI does, for new problems only: `make lint LINT_FLAGS=--new-from-merge-base=origin/main`
3. **Format code**: `gofmt -w <your files>`
4. **Update docs** if needed

### PR Guidelines

- Keep PRs focused (one feature/fix per PR)
- Write clear commit messages
- Add tests for new features
- Update documentation
- Reference related issues

### Commit Messages

```
<type>: <description>

[optional body]

[optional footer]
```

Types:
- `feat`: New feature
- `fix`: Bug fix
- `docs`: Documentation
- `refactor`: Code refactoring
- `test`: Adding tests
- `chore`: Maintenance tasks

Example:
```
feat: Read Shopware logs

- Add a parser for var/log/prod-<date>.log
- Add samples of two versions

Closes #123
```

---

## Testing Guidelines

### Unit Tests

Test individual functions:

```bash
go test -v ./internal/parser/...
```

### Integration Tests

Test component interactions (requires ClickHouse):

```bash
BLAZELOG_TEST_CLICKHOUSE=localhost:9000 make test-integration
```

### Browser Tests

```bash
cd e2e && npm ci && npx playwright install chromium && cd ..
make build-server
./scripts/run-e2e.sh
```

### Benchmarks

```bash
make benchmark   # API and gRPC server
```

---

## Debugging

### Server Logs

```bash
./build/blazelog-server --config configs/server-local.yaml --verbose
```

### Agent Logs

```bash
./build/blazelog-agent --config configs/agent-local.yaml --verbose
```

### gRPC Debugging

```bash
# Enable gRPC tracing
export GRPC_GO_LOG_VERBOSITY_LEVEL=99
export GRPC_GO_LOG_SEVERITY_LEVEL=info
```

---

## Release Process

1. Create a tag on `main`: `git tag v1.2.3`
2. Push it: `git push origin v1.2.3`

CI (`.github/workflows/release.yml`) then builds the binaries and Docker images, publishes them and creates the GitHub release with notes. The version comes from the tag.

---

## Getting Help

Open an [issue](https://github.com/good-yellow-bee/blazelog/issues).

---

## See Also

- [Architecture Overview](ARCHITECTURE.md) - System design
- [Protocol Specification](protocol.md) - gRPC protocol
- [Configuration Reference](CONFIGURATION.md) - All settings
