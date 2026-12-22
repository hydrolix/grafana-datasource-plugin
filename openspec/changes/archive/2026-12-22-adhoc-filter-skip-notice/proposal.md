## Why

`$__adHocFilter` drops a filter whose column the queried table does not have,
and says nothing. That is right for a dashboard whose panels read several
tables, but it also hides two failures: a filter on a name that was removed or
renamed on the table, and a filter on a name that was added after the backend
last read the table's columns. Each returns unfiltered rows while the filter
chip still shows the filter (review of PR #287, CFB-4795).

## What Changes

- A panel shows a warning icon when an ad hoc filter applied to none of its
  query's `$__adHocFilter` macros and its key is not a column of the
  dashboard's ad hoc table. Hovering the icon names the keys and the table.
- A filter skipped by design, whose key is a column of the ad hoc table but
  not of the panel's table, stays silent, as today.
- The frontend sends the resolved ad hoc table with each query that carries
  ad hoc filters. The field is part of the request only and is not saved in the
  dashboard.
- The backend's datasource wrapper defines its own `QueryData`, which calls the
  `sqlds` one and adds the notices to the returned frames. `sqlds` remains the
  only query path.
- The generated SQL does not change: a skipped filter is still left out, and
  `1=1` is still returned when no filter applies.
- No new setting, no new caching, not breaking. The check reads the ad hoc
  table's column map through the existing per-user lookup.
- Go unit and Playwright e2e coverage.

## Capabilities

### New Capabilities

- `adhoc-filter-skip-notice`: when a skipped ad hoc filter is reported on the
  panel, and what the report says.

### Modified Capabilities

- `hdx-adhoc-filter-macro-secure`: a filter whose key is not in the table's
  columns is still left out of the SQL, but no longer always silently; whether
  it is reported follows `adhoc-filter-skip-notice`.
- `hdx-query-models`: `HdxQuery` carries the dashboard's ad hoc table.
- `hdx-sqlds-wrapper`: `HdxSqlDatasource` defines its own `QueryData` around
  the embedded one.

## Impact

- Backend: `pkg/plugin/hdx_sqlds.go`, `pkg/plugin/driver.go` (`MutateQuery`),
  `pkg/plugin/macros_adhoc.go`, `pkg/plugin/models`.
- Frontend: `src/datasource.ts` (`applyTemplateVariables`), `src/types.ts`.
- Cluster load: at most one extra DESCRIBE of the ad hoc table per user, only
  when a filter is skipped on a panel that reads another table. It goes through
  the existing per-user column lookup, so repeated checks within its lifetime
  reuse the already-fetched map.
- OpenSpec: the `hdx-sqlds-wrapper` delta builds on the open
  `connection-error-messages` change, which modifies the same requirement.
