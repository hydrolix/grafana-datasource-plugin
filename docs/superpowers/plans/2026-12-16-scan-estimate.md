# Scan Estimate Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show an experimental, opt-in scan estimate (`~2.1B rows scanned · 340 partitions · 1.2 TiB`, colored by cost tier) in the query editor's validation bar.

**Architecture:** A new `/estimate` backend resource interpolates the query like `/validate`, walks the AST to find every table read and the catalog filter implied by its primary-key predicates, runs one `` `table#.catalog` `` aggregate per table in parallel through `MetadataProvider.executeQueryJSON`, sums the results and rates them against `jsonData.scanEstimate` thresholds. The editor calls it after a non-error validation, keyed on the validation key plus the range floored to the minute.

**Tech Stack:** Go (grafana-plugin-sdk-go, sqlds, `github.com/hydrolix/clickhouse-sql-parser/parser`, testify), TypeScript/React (`@grafana/ui`, Jest, Testing Library).

**Spec:** `docs/superpowers/specs/2026-12-16-scan-estimate-design.md` (vocabulary: `GLOSSARY.md`; source decision: `docs/adr/0001-scan-estimate-from-sql-catalog.md`).

## Global Constraints

- Off by default: `jsonData.scanEstimate.enabled` must be `true` for the editor to call `/estimate`.
- Threshold defaults: partitions cheap below `100`, expensive above `1000`; GiB cheap below `2`, expensive above `10`; risky in between. 1 GiB = 2^30 bytes.
- Catalog timeout: `hdx_query_catalog_timeout_ms` from the request's query settings, else `5000` ms.
- Copy: `rows scanned`, `partitions`, `whole table: ` prefix, `exceeds hdx_query_max_partitions = N`, `Estimate unavailable`.
- Settings parsing for `scanEstimate` is tolerant: a bad value falls back to its default; it never fails the datasource.
- Frontend errors via `logError`, never `console.error`. Go logs never carry secrets.
- Formatting: never plain `prettier --write`; use `npx prettier --no-config --trailing-comma es5 --write <touched files>`.
- Names are descriptive — no single-letter locals, receivers or loop indices in new code.
- Do not modify `.config/`.
- Quality gates before PR: `npm run typecheck`, `npm run lint`, `npm run test:ci` (count ≠ 0), `go vet ./...`, `golangci-lint run`, `go test -race ./...` (Go via the dev container, see `build-plugin` skill).

## Review Focus

1. A bound whose value side contains a subquery (`ts >= (SELECT max(ts) FROM other)`) would run a second scan inside the catalog query; it must count as **no bound**. Test in Task 2.
2. A string-literal bound (`ts >= '2026-12-01 00:00:00'`) must pass through verbatim, not be dropped. Test in Task 2.
3. A window with no partitions must render `~0 rows scanned · 0 partitions · 0 B`, rated cheap — not "unavailable". Test in Task 4.
4. One table's catalog query fails while another succeeds: the whole estimate is unavailable, never a partial sum. Test in Task 4.
5. Changing only the dashboard range while validation holds a PK **warning** must re-estimate without re-validating. Test in Task 7.

---

### Task 1: Estimate models and threshold settings

**Files:**
- Create: `pkg/plugin/models/estimate.go`, `pkg/plugin/models/estimate_test.go`
- Modify: `pkg/plugin/models/settings.go` (struct field + parse in `NewPluginSettings`), `pkg/plugin/models/settings_test.go`

**Interfaces:**
- Produces:
  ```go
  type CostTier string // "cheap" | "risky" | "expensive"
  const (TierCheap CostTier = "cheap"; TierRisky = "risky"; TierExpensive = "expensive")

  type ScanEstimateSettings struct {
      PartitionsCheapBelow, PartitionsExpensiveAbove uint64
      GiBCheapBelow, GiBExpensiveAbove               float64
  }
  func DefaultScanEstimateSettings() ScanEstimateSettings // 100, 1000, 2, 10
  func (s ScanEstimateSettings) Rate(partitions, bytes uint64) CostTier

  type EstimateResult struct {
      Skipped       bool     `json:"skipped,omitempty"`
      Unavailable   string   `json:"unavailable,omitempty"`
      Rows          uint64   `json:"rows"`
      Partitions    uint64   `json:"partitions"`
      Bytes         uint64   `json:"bytes"`
      WholeTable    bool     `json:"wholeTable,omitempty"`
      Tier          CostTier `json:"tier,omitempty"`
      MaxPartitions uint64   `json:"maxPartitions,omitempty"` // set only when Partitions exceeds it
  }
  ```
  `PluginSettings.ScanEstimate ScanEstimateSettings` (always populated; defaults when absent).
- jsonData shape: `"scanEstimate": {"enabled": bool, "partitionsCheapBelow": n, "partitionsExpensiveAbove": n, "gibCheapBelow": n, "gibExpensiveAbove": n}`. `enabled` is read by the frontend only.

- [ ] **Step 1: Write failing tests** — `TestScanEstimateSettings_Rate` table: `(99, 0)→cheap`, `(100, 0)→risky`, `(1000, 0)→risky`, `(1001, 0)→expensive`, `(0, 2<<30 - 1)→cheap`, `(0, 2<<30)→risky`, `(0, 10<<30 + 1)→expensive`, `(50, 11<<30)→expensive` (worse wins), `(5000, 0)→expensive`. `TestNewPluginSettings_ScanEstimate`: absent → defaults; full object → parsed; `"partitionsCheapBelow": "abc"` → defaults for that pair and no error; cheap `≥` expensive for a pair → that pair's defaults; non-object `scanEstimate` → defaults, no error.
- [ ] **Step 2: Run** `go test ./pkg/plugin/models/ -run 'ScanEstimate'` — expect FAIL (undefined).
- [ ] **Step 3: Implement** the types above and parsing. Reuse the existing `parseUint`-style helpers for numeric coercion but swallow their errors (log `Warn` with the key, no value secrecy concern). Validate each pair independently.
- [ ] **Step 4: Run** the same command — expect PASS.
- [ ] **Step 5: Commit** `feat(estimate): cost tier model and scanEstimate thresholds`

---

### Task 2: Catalog filter for one SELECT

The core: turn a SELECT's primary-key predicates (and its readers') into a catalog `WHERE` string.

**Files:**
- Create: `pkg/plugin/estimate_filter.go`, `pkg/plugin/estimate_filter_test.go`

**Interfaces:**
- Consumes: `selectGraph`, `newSelectGraph`, `namedColumn`, `cte.IdentName` (all existing, `pkg/plugin/validator.go`).
- Produces:
  ```go
  // keyColumns describes how a table's primary timestamp can be named in a predicate.
  type keyColumns struct {
      column    string            // leading primary-key column
      identity  []string          // aliases whose expression is the column itself
      monotonic map[string]string // alias name -> function name, e.g. "day" -> "toStartOfDay"
      opaque    []string          // other aliases whose expression references the column
  }
  var errUnestimable = errors.New("query cannot be estimated")
  // catalogFilter returns the catalog WHERE for rows read by sq; "" means every partition.
  func (g selectGraph) catalogFilter(sq *parser.SelectQuery, keys keyColumns, qualifiers []string) (string, error)
  func classifyAliases(column string, aliases map[string]string) keyColumns
  ```
  `qualifiers` = names a qualified column may use for this table (its alias and table name); a bare column always matches.

Rules (spec §3–5), per top-level `AND` conjunct of `PREWHERE` then `WHERE`:

| Predicate (either operand order; flip the operator when the key is on the right) | Catalog predicate |
|---|---|
| key `>=`/`>` v | `max_timestamp >= (v)` |
| key `<=`/`<` v | `min_timestamp <= (v)` |
| key `=` v | both of the above |
| key `BETWEEN` a `AND` b | `max_timestamp >= (a)` and `min_timestamp <= (b)` |

- "key" = the column or an identity alias → use `min_timestamp`/`max_timestamp`; a monotonic alias `f` → `f(max_timestamp, <remaining args>)` / `f(min_timestamp, …)`; an opaque alias in any comparison → `errUnestimable`.
- `v` must reference no column and contain no subquery; otherwise the conjunct contributes nothing. Function names (`now()`, `toDateTime(…)`) are not columns.
- Anything else (`OR`, `NOT`, `IN`, key vs column) contributes nothing.
- Combination: own predicates joined with `AND`, each parenthesised. If `sq` has readers (`g.readers[sq]`), AND with `(r1) OR (r2) …` over each reader's own `catalogFilter` (recursive, cycle guard like `selectGraph.filters`); a reader returning `""` makes the whole OR `""`.
- Monotonic function set: names with prefix `toStartOf`, plus `toDate`, `toDateTime`. Alias qualifies only if it is a call to one of these whose first argument names the key column and whose other arguments reference no column.

- [ ] **Step 1: Write failing tests** `TestCatalogFilter` (table-driven; parse SQL, take the innermost single-source SELECT on `t`, keys `{column: "ts"}` unless stated):
  - `WHERE ts >= toDateTime(1000) AND ts <= toDateTime(2000)` → `(max_timestamp >= (toDateTime(1000))) AND (min_timestamp <= (toDateTime(2000)))`
  - `WHERE toDateTime(1000) < ts` → `(max_timestamp >= (toDateTime(1000)))`
  - `WHERE ts = toDateTime(5)` → both sides with `toDateTime(5)`
  - `WHERE ts BETWEEN now() - INTERVAL 1 DAY AND now()` → both sides
  - `PREWHERE ts > now() - 60 WHERE status = 200` → only the `ts` predicate
  - `WHERE ts > now() - 60 OR status = 200` → `""`
  - `WHERE ts > other_ts` → `""`
  - `WHERE ts >= (SELECT max(ts) FROM other)` → `""` (Review Focus 1)
  - `WHERE ts >= '2026-12-01 00:00:00'` → `(max_timestamp >= ('2026-12-01 00:00:00'))` (Review Focus 2)
  - `FROM db.t AS x WHERE x.ts > now()` with qualifiers `["x","t"]` → bounded; `WHERE y.ts > now()` → `""`
  - identity alias: keys `{column:"toStartOfDay(reqTimeSec)", identity:["reqTimeSec"]}`, `WHERE reqTimeSec >= toDateTime(1)` → `(max_timestamp >= (toDateTime(1)))`
  - monotonic alias: keys `{column:"ts", monotonic:{"day":"toStartOfDay"}}`, `WHERE day >= toDate('2026-12-01')` → `(toStartOfDay(max_timestamp) >= (toDate('2026-12-01')))`
  - opaque alias: keys `{column:"ts", opaque:["bucket"]}`, `WHERE bucket > 3` → `errUnestimable`
  - CTE reader: `WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now() - 60` on the CTE body → `((max_timestamp >= (now() - 60)))`
  - two readers, one unbounded → `""`; two bounded readers → `((… ) OR (…))`
  
  `TestClassifyAliases`: `{"reqTimeSec": "`toStartOfDay(reqTimeSec)`"}` with column `toStartOfDay(reqTimeSec)` → identity; `{"day": "toStartOfDay(ts)"}` → monotonic `toStartOfDay`; `{"day": "toStartOfInterval(ts, INTERVAL 5 minute)"}` → monotonic; `{"b": "intDiv(toUnixTimestamp(ts), 60)"}` → opaque; `{"x": "other"}` → ignored.
- [ ] **Step 2: Run** `go test ./pkg/plugin/ -run 'TestCatalogFilter|TestClassifyAliases'` — expect FAIL.
- [ ] **Step 3: Implement.** Render operands with `parser.Format` (the validator already uses it); compare test strings after that formatter, adjusting expected spacing to its output rather than the plan's if they differ only in whitespace.
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `feat(estimate): derive catalog filter from primary-key predicates`

---

### Task 3: Table reads for a whole statement

**Files:**
- Create: `pkg/plugin/estimate_tables.go`, `pkg/plugin/estimate_tables_test.go`

**Interfaces:**
- Consumes: Task 2 (`catalogFilter`, `classifyAliases`, `errUnestimable`, `keyColumns`); `pkResolver`, `aliasResolver`, `primaryKeyColumn`-style lookup, `databaseOf` (validator.go).
- Produces:
  ```go
  type tableRead struct {
      database, table string // database "" = connection default
      filter          string // "" = whole table
  }
  // tableReads lists every table the statement reads. errUnestimable when any
  // source cannot be estimated; any other error is a metadata failure.
  func tableReads(ctx context.Context, stmt *parser.SelectQuery, headers http.Header,
      resolvePK pkResolver, resolveAliases aliasResolver) ([]tableRead, error)
  ```

Rules:
- Visit every SELECT (`newSelectGraph(stmt).selects`) and every source in its FROM, through JOIN trees (left and right), stripping `AS` aliases.
- Sources: a `TableIdentifier` naming a CTE (no database, name in `cteBodies`) or a subquery → skip (its body is visited as its own SELECT). A table function → `errUnestimable`. Database `system`, `information_schema` or `INFORMATION_SCHEMA`, or a table name containing `#` or a backtick → `errUnestimable`.
- Primary key: `resolvePK`; `ErrPrimaryKeyNotFound`, empty, or not a single named column (`namedColumn`) → `errUnestimable`; other errors are returned as-is.
- Aliases: call `resolveAliases` only when the SELECT (or, for single-source SELECTs, any reader) compares an identifier other than the key column; build `keyColumns` with `classifyAliases`.
- Filter: single-source SELECTs use `graph.catalogFilter(sq, keys, qualifiers)`; a table inside a JOIN uses the same function but with `g.readers` ignored (pass a graph copy without readers or a flag — implementer's choice) and qualifiers = its alias and table name.
- No tables at all → `errUnestimable`.

- [ ] **Step 1: Write failing tests** `TestTableReads` with fake resolvers (pk `ts` for every table unless stated):
  - `SELECT count() FROM t WHERE ts > now() - 60` → `[{"" "t" "(max_timestamp >= (now() - 60))"}]`
  - `SELECT * FROM db.a JOIN db.b ON a.id = b.id WHERE a.ts > now()` → two reads; `a` bounded, `b` filter `""`
  - `SELECT * FROM t UNION ALL SELECT * FROM t WHERE ts > now()` → two reads of `t` (summed later, spec §6)
  - `SELECT * FROM numbers(10)` → `errUnestimable`
  - `SELECT * FROM system.tables` → `errUnestimable`
  - ``SELECT * FROM `t#.catalog` `` → `errUnestimable`
  - `SELECT 1` → `errUnestimable`
  - pk resolver returns `ErrPrimaryKeyNotFound` → `errUnestimable`; returns `errors.New("denied")` → that error
  - `WHERE ts > now()` → alias resolver **not** called; `WHERE day > today()` → called once
- [ ] **Step 2: Run** `go test ./pkg/plugin/ -run TestTableReads` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `feat(estimate): enumerate table reads and unestimable sources`

---

### Task 4: ScanEstimator

**Files:**
- Create: `pkg/plugin/estimator.go`, `pkg/plugin/estimator_test.go`

**Interfaces:**
- Consumes: Task 1 (`models.EstimateResult`, `models.ScanEstimateSettings`), Task 3 (`tableReads`), `HdxInterpolator.interpolate`, `MetadataProvider.executeQueryJSON`, `MetadataProvider.GetPK`, `MetadataProvider.QueryAliases`, `withoutInterpolation`, `looksLikeQuery`.
- Produces:
  ```go
  type ScanEstimator struct { /* interpolator, metadataProvider, thresholds */ }
  func NewScanEstimator(interp *HdxInterpolator, md *MetadataProvider, thresholds models.ScanEstimateSettings) *ScanEstimator
  // Estimate reports problems in the result; it returns an error only when the caller is gone.
  func (e *ScanEstimator) Estimate(ctx context.Context, q models.HdxQuery) (models.EstimateResult, error)
  const defaultCatalogTimeout = 5 * time.Second
  ```

Behavior:
- Interpolate as the validator does. Parse; not exactly one `*parser.SelectQuery` → `Skipped`. `tableReads` → `errUnestimable` → `Skipped`; other error → `Unavailable: err.Error()`.
- Per read, SQL: ``SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM [`db`.]`table#.catalog`[ WHERE <filter>]``. Payload `{"rawSql": sql, "format": 1, "querySettings": q.QuerySettings}`, query ID `scan_estimate`, context `withoutInterpolation(ctx)`.
- Run all reads concurrently under one `context.WithTimeout` of `hdx_query_catalog_timeout_ms` (positive integer in `q.QuerySettings`, else `defaultCatalogTimeout`). First error cancels the rest.
- Any failure → `Unavailable` with the error text; deadline → `Unavailable: "timed out"`; caller cancelled → return `ctx.Err()`.
- Read the three fields from the frame's first row; accept `uint64`, `*uint64`, `int64`, `float64`.
- Sum; `WholeTable` = any read with filter `""`; `Tier = thresholds.Rate(partitions, bytes)`; `MaxPartitions` = the positive integer `hdx_query_max_partitions` from `q.QuerySettings` when `Partitions` exceeds it.

- [ ] **Step 1: Write failing tests** with a fake `metadataDS` like `validatorFixture` (answers `pk_query`, `alias_query`, `scan_estimate`; records requests):
  - `TestEstimate_SumsTablesAndRates`: two tables returning `(3, 1_000, 1<<30)` and `(200, 5_000, 1<<30)` → `{Rows: 6000, Partitions: 203, Bytes: 2<<30, Tier: risky}`; each request's `rawSql` equals the expected catalog SQL and carries the user's `Authorization` header and `querySettings`.
  - `TestEstimate_EmptyWindowIsCheap`: catalog returns `(0, 0, 0)` → `{Tier: cheap}`, not unavailable (Review Focus 3).
  - `TestEstimate_WholeTable`: `SELECT * FROM t` → `WholeTable: true`, SQL has no `WHERE`.
  - `TestEstimate_OneFailureIsUnavailable`: second table's catalog errors `"Not enough privileges"` → `Unavailable` contains it; `Rows == 0` (Review Focus 4).
  - `TestEstimate_TimeoutFromQuerySetting`: `hdx_query_catalog_timeout_ms=50`, fake blocks until context done → `Unavailable: "timed out"` within 1 s.
  - `TestEstimate_ExceedsMaxPartitions`: `hdx_query_max_partitions=100`, catalog `(101, …)` → `MaxPartitions: 100`; `(100, …)` → `MaxPartitions: 0`.
  - `TestEstimate_SkipsUnestimable`: `SELECT * FROM numbers(3)` → `Skipped: true`, no catalog request; `SHOW TABLES` → `Skipped`.
  - `TestEstimate_CallerCancelled`: cancelled ctx → returns `context.Canceled`.
- [ ] **Step 2: Run** `go test ./pkg/plugin/ -run TestEstimate_` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./pkg/plugin/ -run TestEstimate_` — expect PASS.
- [ ] **Step 5: Commit** `feat(estimate): ScanEstimator runs catalog queries per table`

---

### Task 5: `/estimate` resource and wiring

**Files:**
- Modify: `pkg/api/routes.go` (add `Estimator` interface, `Estimate` handler, extend `Routes`), `pkg/api/routes_test.go`
- Modify: `pkg/plugin/hdx_sqlds.go` (field `Estimator *ScanEstimator`, construct after `Validator` with `parsed.ScanEstimate` or defaults when `parsed == nil`), `pkg/plugin/datasource.go` (pass it to `api.Routes`)
- Modify: `.claude/CLAUDE.md` — one bullet under "Datasource specifics" describing `/estimate` (catalog per table, filter from PK predicates, experimental toggle), pointing at the ADR.

**Interfaces:**
- Consumes: Task 4 (`ScanEstimator.Estimate`).
- Produces: `type Estimator interface { Estimate(ctx context.Context, q models.HdxQuery) (models.EstimateResult, error) }`; `func Routes(ds *sqlds.SQLDatasource, v Validator, e Estimator) map[string]func(http.ResponseWriter, *http.Request)`; resource `POST estimate`, request body identical to `/validate` (`Request[QueryData]`), response `Response[models.EstimateResult]`.

- [ ] **Step 1: Write failing tests** in `routes_test.go` mirroring the existing `/validate` tests: decodes `QueryData` into `HdxQuery` (headers preserved), writes `{"error":false,"data":{…}}`; nil estimator → envelope error `"scan estimate is not configured"`; estimator error → envelope error; panic recovered → envelope error.
- [ ] **Step 2: Run** `go test ./pkg/api/` — expect FAIL.
- [ ] **Step 3: Implement**; extract the shared decode (`Request[QueryData]` → `toHdxQuery`) between `Validate` and `Estimate` if it reads cleaner, keeping `Validate`'s behavior.
- [ ] **Step 4: Run** `go vet ./... && go test -race ./pkg/...` — expect PASS.
- [ ] **Step 5: Commit** `feat(estimate): expose /estimate resource`

---

### Task 6: Frontend client and formatting

**Files:**
- Modify: `src/types.ts`, `src/constants.ts`, `src/datasource.ts`, `src/datasource.test.ts`
- Create: `src/components/scanEstimate.ts`, `src/components/scanEstimate.test.ts`

**Interfaces:**
- Produces:
  ```ts
  // types.ts
  export interface ScanEstimateOptions { enabled?: boolean; partitionsCheapBelow?: number;
    partitionsExpensiveAbove?: number; gibCheapBelow?: number; gibExpensiveAbove?: number; }
  // HdxDataSourceOptions gains: scanEstimate?: ScanEstimateOptions;
  export type CostTier = "cheap" | "risky" | "expensive";
  export interface EstimateResult { skipped?: boolean; unavailable?: string; rows: number;
    partitions: number; bytes: number; wholeTable?: boolean; tier?: CostTier; maxPartitions?: number; }
  export type EstimateState =
    | { status: "idle" } | { status: "estimating" }
    | { status: "unavailable"; reason: string }
    | { status: "ready"; result: EstimateResult };
  // constants.ts
  export const ESTIMATE_QUERY_SOURCE = "query-estimate";
  // datasource.ts
  estimateQuery(query: HdxQuery, context: InterpolationContext, requestId: string): Promise<EstimateResult | undefined>
  // scanEstimate.ts
  export function estimateKey(validationKey: string, range?: TimeRange): string // `${validationKey}|${floor(from/60000)}|${floor(to/60000)}`
  export function formatCount(n: number): string   // 950→"950", 1000→"1K", 2_100_000_000→"2.1B", 1_250_000→"1.3M", 3e12→"3T"
  export function formatBytes(n: number): string   // 0→"0 B", 1536→"1.5 KiB", 1.2*2**40→"1.2 TiB"
  export function estimateText(result: EstimateResult): string // "[whole table: ]~{formatCount(rows)} rows scanned · {partitions en-US} partitions · {formatBytes(bytes)}"
  export function toEstimateState(result: EstimateResult): EstimateState // skipped→idle, unavailable→unavailable, else ready
  ```

- [ ] **Step 1: Write failing tests.** `scanEstimate.test.ts`: the examples above; `estimateText({rows: 2_100_000_000, partitions: 1340, bytes: 1.2*2**40})` → `"~2.1B rows scanned · 1,340 partitions · 1.2 TiB"`; with `wholeTable` → starts `"whole table: ~"`; `estimateKey` equal for 10:00:05 and 10:00:55, different for 10:01:00. `datasource.test.ts`: `estimateQuery` posts resource `"estimate"` with the same `data` shape as `validateQuery` but `query_source`/`app` = `"query-estimate"`, passes `{ requestId, showErrorAlert: false }`, returns `undefined` on a cancelled request, throws on `{error: true}`.
- [ ] **Step 2: Run** `npx jest src/components/scanEstimate.test.ts src/datasource.test.ts` — expect FAIL.
- [ ] **Step 3: Implement.** Share the request-body construction between `validateQuery` and `estimateQuery` via one private method taking the query source.
- [ ] **Step 4: Run** the same — expect PASS; `npm run typecheck`.
- [ ] **Step 5: Commit** `feat(estimate): frontend client and formatting`

---

### Task 7: Editor display, triggering and config toggle

**Files:**
- Modify: `src/components/ValidationBar.tsx` (+ test), `src/components/QueryEditor.tsx`, `src/components/QueryEditor.test.tsx`, `src/components/ConfigEditor.tsx` (+ its test), `src/labels.ts`

**Interfaces:**
- Consumes: Task 6 (`estimateQuery`, `estimateKey`, `estimateText`, `toEstimateState`, `EstimateState`).
- Produces: `ValidationBar` props `{ state: ValidationState; estimate?: EstimateState }`; test id `query-scan-estimate`; labels `labels.scanEstimate.{tooltip, unavailable, estimating, exceeds}` and `labels.components.config.editor.scanEstimate.{label, description, testId}` (toggle label `Scan estimate (experimental)`).

Display (right side of the bar; left side unchanged):
- `ready` → `estimateText(result)` colored by tier: cheap `theme.colors.success.text`, risky `warning.text`, expensive `error.text`; when `maxPartitions` set, append ` · exceeds hdx_query_max_partitions = {maxPartitions}` in `error.text`. Tooltip: `Upper bound from partition metadata; the query may read less. Experimental.`
- `unavailable` → `Estimate unavailable` in `text.secondary`, tooltip = reason.
- `estimating` → `Estimating…` in `text.secondary`. `idle` → nothing.

Triggering in `QueryEditor`:
- Enabled only when `props.datasource.instanceSettings.jsonData.scanEstimate?.enabled === true`.
- `ready = validation?.key === validationKey && (status === "valid" || status === "warning")`.
- `key = estimateKey(validationKey, props.range)`; `useDebounce(…, VALIDATION_DEBOUNCE_MS, [key, ready])`; stable `requestId` ref (cancels superseded calls); late responses ignored via a latest-key ref, same as validation; thrown errors → `logError(…, {source: "query-estimate"})` and `unavailable` with the message.

- [ ] **Step 1: Write failing tests.** `ValidationBar`: renders tier colors' class per tier, the exceeds suffix, unavailable tooltip text, nothing for idle. `QueryEditor` (fake timers, mocked `validateQuery`/`estimateQuery`): disabled → `estimateQuery` never called; validation error → never called; validation warning → called once; then a range change of 2 minutes with the same SQL → `estimateQuery` called again and `validateQuery` **not** called again (Review Focus 5); range change of 20 seconds within the same minute → not called again. `ConfigEditor`: toggle writes `jsonData.scanEstimate.enabled` and preserves other `scanEstimate` keys.
- [ ] **Step 2: Run** `npx jest src/components` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `npm run typecheck && npm run lint && npm run test:ci` — expect PASS with non-zero test count; format touched files with the prettier command in Global Constraints.
- [ ] **Step 5: Commit** `feat(estimate): show scan estimate in the query editor`

---

### Task 8: Gates and handoff for manual testing

- [ ] **Step 1:** Run all gates in Global Constraints (Go ones inside the dev container per `build-plugin`); `npm run build` produces a clean `dist/`.
- [ ] **Step 2:** Hand to the user for manual checks on `qe-innovations-2`, with this checklist: toggle on; bounded query shows cheap/risky/expensive as expected against `hdx-estimate` for the same window; `SELECT * FROM t` shows `whole table:`; a user without `select_catalog_sql` sees `Estimate unavailable`; `hdx_query_max_partitions` set low shows the exceeds suffix; a summary table filtered on `reqTimeSec` is bounded.
