# Hydrolix Grafana Datasource Plugin — Coding Reference

Day-to-day reference for working in this repo. The high-level coding
principles (MUST/SHOULD/CAN tiers, datasource invariants, testing
philosophy, OpenSpec artifact rules) live in `openspec/config.yaml` so
OpenSpec artifacts also pick them up. This file is for specifics: paths,
commands, quality gates, project quirks, and pointers to the skills.

## Skills (use these for build / run / e2e)

Prefer invoking the skill over hand-rolling commands — they cover the
dist/ ↔ working-tree sync rules, the docker-compose service map, locator
patterns, and the host-vs-container build split.

**Layout:** skill *bodies* are canonical in `.config/AGENTS/skills/<name>.md`,
shared across harnesses. `.claude/skills/<name>/SKILL.md` and
`.codex/skills/<name>/SKILL.md` are frontmatter-only stubs that `@`-import the
body. **Edit the body in `.config/AGENTS/skills/`, never the stubs** — an edit to
one stub silently diverges from the other harness. This mirrors the scaffold's
own fan-in pattern (`CLAUDE.md` / `AGENTS.md` / `GEMINI.md` →
`.config/AGENTS/instructions.md`).

**⚠ The skill bodies live inside `.config/`, which `create-plugin update`
regenerates in place.** The scaffold's blanket "never edit `.config/`" rule does
not apply to `.config/AGENTS/skills/` — those files are ours — but the update
hazard is real: **keep them committed**, and after running `create-plugin update`
diff `.config/AGENTS/skills/` and restore anything it clobbered. There is no
copy outside `.config/` to fall back on.


- **`build-plugin`** — frontend webpack bundle (`dist/module.js*`)
  and Go backend binary (`dist/gpx_plugin_*`). Covers when each needs a
  rebuild, watch vs one-shot, and the typecheck/lint/unit verification
  chain. Invoke for any task touching `src/`, `pkg/`, `Magefile.go`, or
  `webpack.config.ts`.
- **`stack-run`** — docker-compose dev stack (Grafana with the
  plugin bind-mounted, ClickHouse, Keycloak, on-demand playwright). Covers
  `docker compose up` semantics, the `dist/` prerequisite, **serving plugin
  artifacts from an alternate folder** (any path, live or frozen, via an
  ephemeral compose override), switching Grafana versions, hot-reload, delve
  attach, OAuth/anonymous auth, ClickHouse fixture access.
- **`e2e-dev`** — Playwright tests via the docker-compose
  `playwright` service. Covers locator patterns (Grafana react-select,
  Monaco editor, panel chrome), state-dependent QueryEditor interactions,
  and timeout/retry expectations.
- **`validate-plugin`** — pre-release gate: zips `dist/` and runs Grafana's
  official `@grafana/plugin-validator`. Supersedes the generic scaffold recipe
  with this repo's deviations (`-sourceCodeUri` is mandatory, `buildAll` only).
  Invoke before publishing or submitting a release artifact.
- **`e2e-run-zip`** — run the stack / e2e against a *packaged*
  plugin zip (release/RC artifact) instead of `dist/`. Unpacks into a
  timestamped `dist_<ts>/dist` sandbox with copies of the compose artifacts,
  then delegates bring-up to `stack-run` in frozen mode (read-only mount +
  `DEV=false`) so the mage-watcher can't rebuild the packaged binary. No
  `dist/` substitution; sandbox cleanup requires user approval. Invoke for
  "test this plugin package / zip".

## Layout

| Path                              | What                                           |
|-----------------------------------|------------------------------------------------|
| `src/`                            | TypeScript + React frontend                    |
| `src/datasource.ts`               | `DataSource` extends `DataSourceWithBackend`   |
| `src/module.ts`                   | Plugin module — `setConfigEditor`, `setQueryEditor`, `setAnnotationSupport` |
| `src/editor/metadataProvider.ts`  | Schema/autocomplete; `ZERO_TIME_RANGE` sentinel |
| `src/plugin.json`                 | Capabilities manifest                          |
| `src/types.ts`                    | `HdxQuery`, `QueryType`, datasource options    |
| `pkg/`                            | Go backend (sqlds-based)                       |
| `pkg/plugin/driver.go`            | Backend driver; `panelId` / `panelName` attribution at `:421-467` |
| `tests/`                          | Playwright e2e                                  |
| `tests/helpers.ts`                | Shared e2e helpers                              |
| `dist/`                           | Built artifacts (`module.js*`, `gpx_plugin_*`)  |
| `.config/AGENTS/skills/`          | Canonical skill bodies (shared by `.claude` + `.codex` stubs) |
| `openspec/`                       | OpenSpec config and changes                     |
| `openspec/config.yaml`            | General coding principles + artifact rules     |
| `openspec/changes/`               | Active change proposals                        |
| `Magefile.go`                     | Go build targets                               |
| `docker-compose.yaml`             | Dev stack definition                           |

## Package management

- Package manager: **npm**. Lockfile is `package-lock.json`. No pnpm, no yarn.
- Frequently used scripts (full list in `package.json`):
  - `npm run typecheck` — `tsc --noEmit`
  - `npm run lint` — `eslint --cache .`
  - `npm test` — Jest in **watch mode on changed files only** (`jest --watch --onlyChanged`); use `npm run test:ci` for a one-shot full sweep
  - `npm run build` — webpack production bundle (`dist/module.js*`)
  - `npm run e2e` — Playwright (prefer `e2e-dev` skill)

Git hooks are managed by `pre-commit` (`.pre-commit-config.yaml`; run
`pre-commit install` once per clone). Commit stage: gofmt, golangci-lint on
changed code, eslint. Push stage: full golangci-lint, `go test -race`,
typecheck, jest. CI runs golangci-lint (with gosec) and govulncheck. Keep the
golangci-lint version in `.pre-commit-config.yaml` and
`.github/workflows/lint-backend.yml` in step, and bump the hooks'
`language_version` with go.mod's Go version.

Go is built via `mage` **inside the dev container**, not on the host.
Host Go picks up the wrong toolchain. See `build-plugin`.

## Quality gates (pre-PR)

| Gate                                | Level | Notes                       |
|-------------------------------------|-------|------------------------------|
| `npm run typecheck`                 | MUST  | also runs the `@ts-expect-error` cases in `src/types.typecheck.ts`; its exports are unused on purpose |
| `npm run lint`                      | MUST  |                              |
| `npm run test:ci`                   | MUST  | `--passWithNoTests`: check count ≠ 0 |
| `go vet ./...`                      | MUST  |                              |
| `golangci-lint run`                 | MUST  |                              |
| `go test -race ./...`               | MUST  |                              |
| E2E via `e2e-dev`        | SHOULD | for behavior-affecting changes |
| `npm run build` produces clean dist | MUST  | before running e2e            |

## Datasource specifics

- `src/datasource.ts` holds no per-request instance state — the old
  `this.options` / `this.filters` request caching is gone. Callers pass
  context explicitly: `InterpolationContext` (`src/types.ts` — `range`,
  `interval`, `filters`) is built by `QueryEditor` and handed to
  `interpolateQuery` / `getInterpolatedQuery`; the ad-hoc hooks
  (`getTagKeys` / `getTagValues`) read range + filters from the options
  argument Grafana passes them.
- `adHocPreloadRange()` resolves the ad-hoc preload window for **keyed
  tables only** (the ones whose `system.tables.primary_key` is non-empty):
  options range → template-service range (defensive since the Grafana 11
  floor; it was load-bearing on 10.4, which never populated
  `options.timeRange`) → trailing-24h lookback.
  The result is capped to the datasource's `adHocTimeRangeLookback`
  (default 24h, `AD_HOC_PRELOAD_LOOKBACK_SECONDS`; parsed by
  `parseLookbackSeconds`), which also sizes the fallback window and the
  `hdx_query_max_timerange_sec` guardrail. Metadata queries snap endpoints
  via `round: "5m"` so repeated dropdown opens issue identical SQL.
- A table with no primary key resolves `metadataProvider.primaryKey()` to
  `""` (a memoized value, not an error). The preload builders in `src/ast.ts`
  then leave the `${timeFilter}` slot empty — no `$__timeFilter`, no range,
  no cap — and the statement is bounded by `topK(100)`, the
  `hdx_query_max_execution_time = 10` breaker, and the shared `SETTINGS`
  suffix alone. Only `""` selects that form: a lookup that rejects (response
  with `errors`) is not memoized and issues no preload at all.
- `ZERO_TIME_RANGE` is the sentinel `{from: 0, to: 0}` defined in
  `src/editor/metadataProvider.ts`. `executeQuery` substitutes it when no
  range is passed; it means "this metadata query has no time macro" and is
  valid for any statement that carries none — the unfiltered `system.*` /
  `DESCRIBE` lookups and the keyless ad-hoc preloads. It must never reach a
  query carrying `$__timeFilter()` (it resolves to a 1970 window that
  returns no rows).
- Annotation queries (spec: `annotations`) arrive from Grafana with
  `app === CoreApp.Dashboard`. The plugin retags them at `query()` entry
  to `app === 'annotation'` (spread copy, detected via
  `isAnnotationRequest`) so they reach the backend correctly attributed.
- Macro expansion lives server-side via the `/interpolate` backend resource
  (`getInterpolatedQuery` in `datasource.ts`). The frontend ships SQL +
  range + interval + filters; do not duplicate macro logic on the frontend.
- The query editor's validation bar calls the `/validate` backend resource
  (`pkg/plugin/validator.go`): it interpolates in-process (so request headers
  survive), dry-runs `EXPLAIN` through `MetadataProvider.executeQueryJSON`
  (the sqlds path; `withoutInterpolation(ctx)` stops `HdxInterpolator` from
  expanding the already-expanded SQL again), then warns when no filter —
  its own, or every reader's for a CTE body or FROM subquery — references a
  table's leading primary-key column or an ALIAS whose expression is that
  column (Hydrolix summary tables:
  ``reqTimeSec ALIAS `toStartOfDay(reqTimeSec)` ``). Aliases come from an uncached `DESCRIBE`
  (`QueryAliases`; Hydrolix's `system.columns` omits ALIAS columns), issued
  only when the column itself is unfiltered. Query problems go in the response
  `data`; the envelope `error` is only for failing to validate. The frontend
  expands template variables, including the panel's `scopedVars`, first.
- The experimental `/estimate` resource (`ScanEstimator`) sums each table's
  `table#.catalog` aggregate over the window of a dashboard time macro on its
  primary key in its own SELECT; any other read is whole-table. It is skipped when
  any table can't be estimated, and is unavailable, not an error, when the
  catalog query fails or times out (`hdx_query_catalog_timeout_ms`, default
  5s). The editor shows it only when `jsonData.scanEstimate.enabled`;
  thresholds come from `jsonData.scanEstimate`. Decision:
  `docs/adr/0001-scan-estimate-from-sql-catalog.md`.
- The HTTP transport chain (`transportFor`, `pkg/plugin/transport.go`) wraps
  clickhouse-go's own `*http.Transport`, bottom up: `refuseRedirects` (on the
  raw transport, so a 3xx is refused before any middleware wraps the body),
  the hand-picked SDK middlewares (`sdkMiddlewares`: tracing, datasource
  metrics, user-agent, contextual, error-source, `ResponseLimitMiddleware(0)`),
  `idleConnCloser` (puts `CloseIdleConnections` back; the SDK middlewares are
  `RoundTripperFunc`s and clickhouse-go's `httpConnect.close()` needs it), then
  the exchange mode's 401 watch. Never add `BasicAuthenticationMiddleware` or
  `CustomHeadersMiddleware`: they overwrite the Bearer. The response limit is
  resolved per request from `GF_RESPONSE_LIMIT` in the context's Grafana
  config, which the SDK puts on every handler context; the fallback is 0, no
  limit. `MutateQueryError` maps `httpclient.ErrResponseBodyTooLarge` to
  `responseLimitError`. Metrics are a silent no-op without `datasource_type`,
  so `sdkOptions` always sets the labels.
- `pkg/plugin/driver.go:421-467` attributes queries by `panelId` /
  `panelName` with an `"unknown"` fallback. Annotation queries arrive
  without these — the fallback is expected.

## E2E locator quirks

- Grafana react-select widgets (variable picker, querySettings picker,
  etc.): **always** start with `[data-value=""]`. Other locators silently
  time out for ~12 minutes per miss. Already captured in global memory
  (`feedback_grafana_select_locator`).
- Monaco editor, panel chrome, state-dependent QueryEditor interactions:
  see the `e2e-dev` skill.

## Logging

- Frontend errors: use `@grafana/runtime`'s `logError` (see the `query()`
  error path in `src/datasource.ts`). Never ship `console.error`.
- Go: structured logger that already lives in `pkg/`. Never log secrets
  (auth tokens, OAuth credentials, datasource secure JSON).

## OpenSpec

- Slash commands: `/opsx:propose` (new change), `/opsx:apply` (implement),
  `/opsx:verify` (validate vs artifacts), `/opsx:archive` (finalize).
- General principles and artifact format rules: `openspec/config.yaml`.
- Reference OpenSpec work **by capability name only** (e.g. the `annotations`
  spec), never by status or by a `openspec/changes/...` path — changes get
  archived under a date prefix, so paths and statuses go stale. Look the
  current state up in `openspec/specs/` and `openspec/changes/` when it
  matters.
- A change ships when all artifacts (proposal, design, specs, tasks) are
  done **and** the tasks checklist is complete.

## Findings & memory

- Per-topic exploration notes live in `.claude/findings/` — read before
  starting an open-ended change in the same area.
- Cross-conversation memory is global, at
  `~/.claude/projects/.../memory/`. Salient: the react-select locator
  rule and any other feedback the user has added there.

---

This plugin ships into Grafana's process and talks to a production
Hydrolix cluster. Correctness over cleverness; tests over assumptions.
