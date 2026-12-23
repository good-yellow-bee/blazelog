# Test bench: caused, written, read

Puts the server and the agent of this checkout into known situations and counts, per case:

- **caused**: errors the driver caused, from its own ledger
- **written**: the same errors found in the log files, read again from disk
- **read**: rows blazelog stored for them, asked directly from ClickHouse

Lost = written but not stored. Doubled = stored more often than written. Damaged = stored with
changed, cut, reordered or foreign text, without a whole message, or with a wrong time. Text over
64 KiB may be cut if it ends with the agent's mark.

## Run

Needs Docker with Compose, and `openssl`. Everything runs in containers of its own project; no port is published.

```bash
test/bench/run.sh fast                       # no shop, about two minutes
test/bench/run.sh full                       # adds real durations, about ten minutes
test/bench/run.sh fast -only 'rotate|agent'  # some cases, from either part
```

The table is printed and kept in `build/bench/<time>-<part>/report.md`, next to the agent and
server log of each case. The Go build cache stays in the volumes `blz-bench-go-cache` and
`blz-bench-build-cache`. The Go version is the one of `go.mod`;
`BENCH_GO_IMAGE` picks another image.

CI runs the fast part on every pull request, in the job "Test Bench" of `.github/workflows/ci.yml`; its
report and logs are in the artifact `bench-report`. The samples are part of `go test ./...`.

## Verdicts

| Verdict | Meaning | Exit code |
|---|---|---|
| ok | nothing lost, doubled or damaged | 0 |
| known failure | fails only in the ways listed for it in `known-failures.txt` | 0 |
| FAILED | fails, but is not listed, or not with this kind of failure | 1 |
| PASSES, take it off the list | listed, but passes now | 1 |
| BROKEN | the case itself did not work: a process crashed, a caused error never reached the log, or the count did not settle | 1 |

A fix takes its cases off `known-failures.txt` in the same pull request. `lost-all` in that list means
that nothing is read today; losing only a part is then accepted as progress.

## Good to know

- The agent's masking is off: what is stored is compared word for word with what was written.
- Each case has its own server, agent with its key, database and log folder. The agent reaches the server, and
  the server reaches ClickHouse, through a small proxy that can be cut, stalled or limited.
- Every case ends with everything running again, so a missing entry is lost, not late.
- The fast cases set short flush and reconnect times, or a long flush time where a stop must find
  unsaved entries. The 60 s and 5 min cases of the full part use the default settings.
- Log files live on the container's own disk. Folders shared from macOS send wrong file events.
- Invented entries claim to be five hours old, so a stored arrival time shows up as damage. The web
  cases log the real time; there it would go unnoticed.
- The numbers of a failing case may differ between runs, its verdict may not.
- `runner/` has the build tag `bench`, so `go build ./...` and `go test ./...` skip it. Check it with
  `go vet -tags bench ./test/bench/...`.
