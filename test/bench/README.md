# Test bench: caused, written, read

Puts the server and the agent of this checkout into known situations and counts, per case:

- **caused**: errors the driver caused, from its own ledger
- **written**: the same errors found in the log files, read again from disk
- **read**: rows blazelog stored for them, asked directly from ClickHouse

Lost = written but not stored. Doubled = stored more often than written. Damaged = stored with
changed, cut or foreign text, or with a wrong time.

## Run

Needs Docker only. Everything runs in containers of its own project; no port is published.

```bash
test/bench/run.sh fast                       # no shop, about two minutes
test/bench/run.sh full                       # adds real durations, about ten minutes
test/bench/run.sh fast -only 'rotate|agent'  # some cases, from either part
```

The table is printed and kept in `build/bench/<time>-<part>/report.md`, next to the agent and
server log of each case. The Go build cache stays in the volumes `blz-bench-go-cache` and
`blz-bench-build-cache`. `BENCH_GO_IMAGE` picks another Go image.

CI should run, on every pull request:

```bash
test/bench/run.sh fast
go test ./test/bench/...
```

## Verdicts

| Verdict | Meaning | Exit code |
|---|---|---|
| ok | nothing lost, doubled or damaged | 0 |
| known failure | fails and is listed in `known-failures.txt` | 0 |
| FAILED | fails and is not listed | 1 |
| PASSES, take it off the list | listed, but passes now | 1 |
| BROKEN | the case itself did not work, for example the server did not start | 1 |

A fix takes its cases off `known-failures.txt` in the same pull request.

## Good to know

- Each case has its own server, agent, database and log folder. The agent reaches the server, and
  the server reaches ClickHouse, through a small proxy that can be cut, stalled or limited.
- Every case ends with everything running again, so a missing entry is lost, not late.
- The fast cases set short flush and reconnect times, or a long flush time where a stop must find
  unsaved entries. The 60 s and 5 min cases of the full part use the default settings.
- Log files live on the container's own disk. Folders shared from macOS send wrong file events.
- The numbers of a failing case may differ between runs, its verdict may not.
- `runner/` has the build tag `bench`, so `go build ./...` and `go test ./...` skip it. Check it with
  `go vet -tags bench ./test/bench/...`.
