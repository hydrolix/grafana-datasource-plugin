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

## Considered options

- **Config API `/partitions/`** (what the `hdx-estimate` script does): rejected
  for the auth and paging reasons above.
- **Config API `/stats/`**: aggregates, but over the whole table, with no time
  window.
- **`hdx_query_debug` stats**: reported only after the query has run.
