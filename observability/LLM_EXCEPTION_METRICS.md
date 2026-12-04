# LLM exception metrics regression

The fix starts from official `main` commit
`a2e4d653fe29d5d299b330d4b8d8c2564ce04e86`, with ADK Go v2.3.0 and the
Go 1.26.6 toolchain declared by that commit. The original working tree and its
uncommitted engineering documentation and CI changes remain untouched.

## Behavior and scope

`gen_ai.chat_completions.exceptions` counts a model error returned to ADK once,
including an error after streaming partial content and an error subsequently
recovered by a fallback. The observer now uses `OnModelErrorCallback` and returns
`nil, nil`; ADK still propagates the original error or applies the configured
fallback. `AfterModelCallback` no longer increments the exception counter.
The name, all five existing labels, and the Metrics switch are preserved.

`apps.RunConfig.AppendObservability` installs or moves the observability plugin
to the first position, preserving a supplied observability plugin's options and
business plugins' relative order. A manually assembled Runner/launcher list must
put observability before callbacks that return a response or an error and thus
stop ADK's error callback chain. English and Chinese package READMEs document
this ordering and the metric's counting scope.

This is a Go-specific repair of the ADK Go callback integration, not an imported
Python change. There is no new public API, dependency, configuration key, data
migration, or metric label. Provider SDK internal retries, tool errors, Agent Run
failure rates, V1 backports, exporter delivery guarantees, and production
publication are outside this repair.

## End-to-end evidence

`llm_exceptions_test.go` uses SDK app plugin assembly, the real ADK Runner, an
in-memory session service, controlled models, and a manual metric reader bound
to the existing instruments. Each case runs in a separate process with synthetic
configuration to isolate global provider initialization. Assertions cover metric
values and all five labels, original error identity, partial stream delivery,
unchanged fallback text, and model/fallback call counts.

| Scenario | Model calls | Exceptions | Run result |
| --- | ---: | ---: | --- |
| Success | 1 | 0 | Success |
| Non-streaming error | 1 | 1 | Original error |
| Partial stream followed by error | 1 | 1 | Partial event, then original error |
| Business plugin fallback | 1 | 1 | Original fallback response |
| Agent error callback fallback | 1 | 1 | Original fallback response |
| Metrics disabled | 1 | 0 | Original error |
| One sequential Agent Run with three model calls, second recovered | 3 | 1 | Success, fallback, success |

The same test against the unmodified baseline failed all five error-counting
cases with expected `1`, actual `0`. Restoring only the callback repair while
retaining the baseline app ordering still failed the business-plugin fallback
case with expected `1`, actual `0`. Both repairs are necessary.

`apps/observability_order_test.go` covers empty lists, two business plugins,
existing observability plugins at the first/middle/last position, repeated
assembly, instance preservation, and `PluginConfig.CloseTimeout` preservation.

The optional live ARK test exchanges existing Role credentials lazily through
`ArkTokenProvider`, uses the real Ark adapter and Runner, and makes bounded
requests. A real default-model completion succeeded with exception count `0`;
a nonexistent-model request returned an ARK API error with exception count `1`,
and error identity was preserved. Credential values and API error bodies are
not recorded. This is a live model check, not a deployed AgentKit Runtime test.

## Validation commands and results

- Targeted Runner and plugin-order regression: passed.
- Live ARK success and nonexistent-model checks: passed.
- `go vet ./...`: passed.
- Full CI-equivalent `go mod tidy -diff`, readonly build, and shuffled race tests:
  passed in the final clean-environment run; all packages were included.
- Full `golangci-lint v2.15.0 run --timeout=10m`: baseline has 39 existing
  findings (30 errcheck, 9 staticcheck); these are outside this repair.
- Lint of added/changed code against `a2e4d65`: passed with `0 issues`.
- `git diff --check` and formatting of all changed Go files: passed.

The initial full race run under the user's shell environment failed an existing
missing-credential test because of environment/configuration fallback, and an
existing OTLP server startup probe exceeded its five-second deadline during
concurrent work. Both packages passed on rerun in a clean environment. The final
full run uses the unchanged CI command in a clean environment with
`GOMAXPROCS=4`; no failing tests are excluded or relaxed.

The first lint invocation used a Go 1.26-built binary with the shell's Go 1.27
loader and panicked on a toolchain mismatch. Subsequent lint uses Go 1.26.6
consistently. This mismatch is not a product failure.

Reproduce deterministic checks with:

```sh
go test ./observability ./apps -run 'TestLLMExceptionMetricsRunner|TestAppendObservabilityOrder' -v
go mod tidy -diff
go build -mod=readonly ./...
go vet ./...
go test -mod=readonly -v -race -count=1 -shuffle=on \
  -coverprofile=coverage.out -covermode=atomic ./...
golangci-lint run --timeout=10m
golangci-lint run --timeout=10m --new-from-rev=a2e4d65
```

For optional live validation after supplying Role credentials:

```sh
VEADK_LIVE_ARK=1 go test ./observability -run TestLLMExceptionMetricsLiveArk -v
```

Deployment/release has not been performed. A higher exception curve after
upgrading can indicate corrected reporting rather than increased model faults.

## CI follow-up for PR #117

The initial PR run passed `unit-test` but failed `lint` on unchecked
`TracerProvider.Shutdown` results. The log displayed three locations. A local run with the same lint version
revealed further occurrences in `plugin_test.go` and `serialization_test.go`.
All ten instances across four test files now use
`t.Cleanup` with `require.NoError` and `context.Background()` so cleanup does not
reuse the test context after cancellation. This changes test cleanup only.

The earlier local lint used v2.15.0. The actual workflow's v6 action resolves
`latest` to v1.64.8, as verified from run `47269551223`; its results must be checked
separately from the v2 baseline findings. The affected packages passed shuffled
race tests and lint of the full PR diff against `a2e4d65` reports zero issues.
Full CI-equivalent validation passed again for this follow-up: tidy, readonly
build, and all shuffled race tests, including the final test-cleanup changes.
Full lint with the actual CI version, v1.64.8, now passes without findings.
Remote CI status is reported separately after pushing.
