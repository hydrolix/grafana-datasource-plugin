# Scan estimate in the query editor — design

Agreed 2026-12-16. Terms: `GLOSSARY.md`. Source decision: `docs/adr/0001-scan-estimate-from-sql-catalog.md`.

1. **Surface.** Wherever `QueryEditor` renders (panel edit, Explore, annotation
   editor), on the right of the validation bar:
   `~2.1B rows scanned · 340 partitions · 1.2 TiB`. A whole-table scan prefixes
   `whole table: `. No per-table breakdown. Tooltip: upper bound from partition
   metadata, experimental.
2. **Source.** One `` `table#.catalog` `` query per table read, over the
   existing connection with the same headers and query settings as `/validate`.
   No Config API.
3. **Window.** From the query's own primary-key predicates after macro
   expansion: top-level `AND` conjuncts of `WHERE`/`PREWHERE` using `>=`, `>`,
   `<=`, `<`, `=`, `BETWEEN` against a column-free, row-invariant side, copied
   verbatim into the catalog filter. Any other shape leaves that side open (larger but still an
   upper bound).
4. **Aliases.** An identity alias of the primary key (Hydrolix summary tables)
   is the key. An alias that is a known non-decreasing function of the key
   (`toStartOf*`, `toDate`, `toDateTime`) is applied to the catalog timestamps.
   A SELECT alias reusing a key name may mean either the alias or the column;
   each bound on such a name is the `OR` of the bound under either meaning,
   each compared in its own type (timezone arguments and string or date
   literals make neither meaning a safe stand-in for the other). Any
   other alias derived from the key makes the table unestimable as an operand
   of a top-level comparison; nested in `OR`, `NOT` or `IN` it leaves that side
   open.
5. **CTEs / subqueries.** Bounds also come from the SELECTs reading them, by the
   validator's rule; several readers widen. Only through an allowlisted body: a
   single branch; no `DISTINCT ON`, `LIMIT`, `LIMIT BY`, `OFFSET`, `TOP`,
   `WINDOW` or window functions; plain `GROUP BY` only; the key passed through;
   every consumer a single-source reader; predicate pushdown not disabled
   (`enable_optimize_predicate_expression`, `query_plan_filter_push_down`).
6. **Several tables.** Totals summed. If **any** table read cannot be estimated
   (view, `system.*`, table function, `#.catalog`, unparseable SQL, unknown
   alias), no estimate is shown.
7. **Tier.** Worse of a partition rating and a byte rating. Cheap: < 100
   partitions / < 2 GiB. Expensive: > 1000 partitions / > 10 GiB. Risky:
   between. Colors: theme success / warning / error. Exceeding
   `hdx_query_max_partitions` (query setting, else datasource setting) shows
   `exceeds hdx_query_max_partitions = N` in error color.
8. **Triggering.** Separate `/estimate` resource, called once `/validate` for the
   current key returned valid or the PK warning (not on error). Key = validation
   key + dashboard range floored to 1 minute. Per-table catalog queries run in
   parallel. `hdx_query_catalog_timeout_ms` (query/datasource setting, else
   5000 ms) limits the whole estimate: interpolation, metadata lookups and
   catalog queries. A newer key cancels the in-flight estimate.
9. **Failure.** Catalog refused, timed out or errored: muted
   `Estimate unavailable`, reason in tooltip. Never blocks or colors the query.
10. **Configuration.** Experimental, off by default. Config editor gets only an
    on/off toggle. Thresholds are datasource `jsonData` keys (provisioning / API)
    with the defaults above; the backend computes the tier.
11. **Tests.** Unit tests only. E2E, integration and real-cluster checks are
    manual for now.
