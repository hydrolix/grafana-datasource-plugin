# Scan estimate in the query editor — design

Agreed 2026-12-16. Terms: `GLOSSARY.md`. Source decision: `docs/adr/0001-scan-estimate-from-sql-catalog.md`.

1. **Surface.** Wherever `QueryEditor` renders (panel edit, Explore, annotation
   editor), on the right of the validation bar:
   `~2.1B rows scanned · 340 partitions · 1.2 TiB`. A whole-table scan prefixes
   `whole table: `. No per-table breakdown. Tooltip: upper bound from partition
   metadata, experimental.
2. **Source.** One `` `table#.catalog` `` query per distinct (table, filter),
   counted once per read, over the
   existing connection with the same headers and query settings as `/validate`.
   No Config API.
3. **Window.** The raw SQL is parsed, not interpolated. A table read is
   bounded only by a dashboard time macro (`$__timeFilter`, `$__timeFilter_ms`,
   `$__dateFilter`, `$__dateTimeFilter` / `$__dt`) that is a top-level `AND`
   conjunct of its own SELECT's `WHERE` or `PREWHERE` and filters the table's
   leading primary-key column, bare or qualified by the table's name or alias;
   an argumentless `$__timeFilter` or `$__timeFilter_ms` counts. A bare name
   (or the argumentless form's key name) does not count when the statement
   aliases it to anything but that column (`toStartOfDay(ts) AS ts`, in a
   SELECT list, a WITH, an ORDER BY or inline): ClickHouse reads the alias.
   The catalog filter is the range the macro expands to (same rounding),
   widened to whole seconds; date macros widen to whole days plus two on each side, since the
   Date may be read in another timezone. Every other read is a whole-table
   read: hard-coded ranges, macros under `OR` or on other columns, bounds from
   CTE readers or outer queries.
4. **Aliases.** An identity alias of the primary key (Hydrolix summary tables:
   ``reqTimeSec ALIAS `toStartOfDay(reqTimeSec)` ``) is the key; any other
   alias is another column.
5. **CTEs / subqueries.** Each body is its own SELECT, bounded only by its own
   macros. A WITH alias body counts once per read of it; an unread one counts
   nothing.
6. **Several tables.** Totals summed. No estimate is shown for: a JOIN of any
   kind (including `ARRAY JOIN` and comma joins), a table function, `system.*`
   or `information_schema.*`, a name with `#` or a backtick, a table read by
   `IN` or `dictGet*` / `joinGet*` / `dictHas` / `dictIsIn`, a WITH alias name
   read out of its scope, a table without a single leading key column, a
   statement reading no table, or SQL that is not one parseable SELECT.
7. **Tier.** Worse of a partition rating and a byte rating. Cheap: < 100
   partitions / < 2 GiB. Expensive: > 1000 partitions / > 10 GiB. Risky:
   between. Colors: theme success / warning / error. Exceeding
   `hdx_query_max_partitions` (query setting, else datasource setting) shows
   `exceeds hdx_query_max_partitions = N` in error color.
8. **Triggering.** Separate `/estimate` resource, called once `/validate` for the
   current key returned valid or the PK warning (not on error). Key = validation
   key + dashboard range floored to 1 minute. Per-table catalog queries run in
   parallel. `hdx_query_catalog_timeout_ms` (query/datasource setting, else
   5000 ms) limits the whole estimate: metadata lookups and catalog
   queries. A newer key cancels the in-flight estimate.
9. **Failure.** Catalog refused, timed out or errored: muted
   `Estimate unavailable`, reason in tooltip. Never blocks or colors the query.
10. **Configuration.** Experimental, off by default. Config editor gets only an
    on/off toggle. Thresholds are datasource `jsonData` keys (provisioning / API)
    with the defaults above; the backend computes the tier.
11. **Tests.** Unit tests only. E2E, integration and real-cluster checks are
    manual for now.
