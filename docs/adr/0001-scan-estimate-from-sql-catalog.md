---
status: accepted
---

# Scan estimates read the table catalog over SQL, not the Config API

The query editor's scan estimate (rows scanned, partitions, bytes, before the
query runs) sums each table's `` `table#.catalog` `` view through the query
connection the datasource already holds, with the same credentials, headers
and query settings as `/validate`. The Config API's partitions endpoint carries
the same numbers, but reaching it would mean a second client and a second
authentication path: the Config API takes no username and password (that mode
needs an extra login call), and it accepts a forwarded OAuth token only where
the cluster trusts its issuer. It also pages 10,000 partitions at a time with no
aggregate mode, where the catalog view sums server-side.

## Consequences

- Reading the catalog needs the `select_catalog_sql` permission, which is
  separate from `select_sql`; a user without it sees the estimate as
  unavailable, never as an error on the query. This is one reason the feature
  ships off by default.
- The estimate bounds partitions by time only. Shard-key and index pruning are
  invisible to it, so it is an upper bound.

## Known limitations (accepted for the first version)

The estimate is never lower than what the query reads, but it is often looser
than it could be, or absent.

Counts more than the query reads:

- A table is bounded only by a dashboard time macro (`$__timeFilter`,
  `$__dateFilter`, …) on its primary key in its own SELECT. A hard-coded window,
  any other predicate, a macro inside `OR`, or a macro only in the query that
  reads a CTE or FROM subquery counts the whole table.
- A macro on an ALIAS column whose expression is the key bounds the table only
  when the alias is declared with the key's type, or as a `Date` or `Date32`,
  which widens the window as the date macros do. Any other type counts the
  whole table.
- An alias that reuses a key name anywhere in the statement stops that bare
  name bounding a table in every SELECT, even where ClickHouse would resolve it
  to the column.
- Date macros, and macros on a `Date` alias of the key, widen their window to
  whole days and two more on each side, to cover the plugin and the cluster
  reading the date in different timezones.
- Bytes are the compressed size of whole partitions; the columns a query
  actually reads are not taken into account.

Shows no estimate:

- JOINs of any kind, table functions, a table read through `IN <table>`,
  `dictGet*`, `dictHas`, `dictIsIn` or `joinGet*`, a WITH alias that refers to a
  later one (ClickHouse allows this), `x IN <WITH expression alias>`, escaped
  `$$__` macros, and SQL the parser cannot read.
- The editor runs the estimate only after `/validate` returns valid or the
  unfiltered-primary-key warning, so any other warning (including "validation
  timed out") hides it.

Shows "Estimate unavailable" or a misleading signal:

- A cold whole-table catalog read of a large table can exceed
  `hdx_query_catalog_timeout_ms`; this happened once at 109,553 partitions with
  the 5 s default.
- The catalog query carries every query setting of the panel; one that rejects
  it makes the estimate unavailable.
- `hdx_query_max_partitions` is compared only with the query's and the
  datasource's settings; a limit set on the cluster for a role or user is
  invisible to the plugin.
- `/validate` and `/estimate` use different rules: a query whose time filter
  reaches a table only through the reader of a CTE or FROM subquery passes
  validation without a warning but gets a whole-table estimate.

Not done yet:

- Hydrolix's own read counters (`X-Hdx-Query-Stats`) were not reachable
  through the cluster's edge proxy; accuracy was checked against the Config
  API's partition list and a `count()` of the window instead, and matched
  exactly.
- `/estimate` is gated by the editor toggle only; the backend serves it
  whenever called, with the caller's own credentials.
- The ALIAS-column lookup (an uncached `DESCRIBE`) runs on every estimate in
  which a macro filters some other column and none filters the key.
- Tests are unit tests only; there is no e2e coverage.

## Considered options

- **Config API `/partitions/`** (what the `hdx-estimate` script does): rejected
  for the auth and paging reasons above.
- **Config API `/stats/`**: aggregates, but over the whole table, with no time
  window.
- **`hdx_query_debug` stats**: reported only after the query has run.
