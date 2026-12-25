# Hydrolix Grafana Datasource

A Grafana datasource for querying Hydrolix clusters, with an editor that checks
queries against the cluster before they run.

## Language

### Query cost

**Partition**:
A Hydrolix storage unit holding the rows of one table for a span of time, bounded by its minimum and maximum primary timestamp.
_Avoid_: Block, file, segment

**Catalog**:
The per-table record of partitions — their time bounds, row counts and sizes — readable without touching the data.
_Avoid_: Metadata table, partition list

**Scan Estimate**:
The rows scanned, partitions and bytes a query would read, summed over every table it reads, taken from the catalog before the query runs.
_Avoid_: Query size, cost estimate, row estimate

**Rows scanned**:
The rows in every partition a query must read; an upper bound, never the number of rows the query returns.
_Avoid_: Rows, row count, result size

**Cost Tier**:
The rating of a scan estimate as cheap, risky or expensive: the worse of its partition rating and its byte rating.
_Avoid_: Severity, level, color

**Whole-table scan**:
A table read that no dashboard time macro bounds on its primary key, so its scan estimate covers every partition of that table.
_Avoid_: Full scan, unbounded query
