## Context

- `AdHocFilterMacro` (`pkg/plugin/macros_adhoc.go`) reads the column map of the
  table or CTE it filters and leaves out any filter whose column is not in it.
  When nothing is left it returns `1=1`. Nothing records that a filter was left
  out.
- Grafana sends every dashboard filter to every panel. On a dashboard whose
  panels read several tables, a filter on table A's column is left out of table
  B's panels by design.
- The same mechanism hides two failures: a name removed or renamed on the table
  (the backend's map no longer lists it), and a name published less than the
  map's lifetime ago (the dropdown can offer it before the backend's map lists
  it). Both return unfiltered rows with no error.
- The frontend knows the dashboard's ad hoc table (`adHocFilterTableName()`,
  resolved from the variable named in `adHocTableVariable`). The backend does
  not: template variable values are not sent to it.
- sqlds v5.2.0 (`datasource.go`) runs each query in its own goroutine.
  `MutateQuery` returns a per-query context, and that context reaches the
  interpolator and so the macro. `MutateResponse` is called with the request
  context, not the per-query one, and is not told the query's refID.
- Grafana's panel header keys frame notices by severity
  (`PanelHeaderNotices`, "dedupe on severity", v13.2.1): a panel shows one icon
  per severity, carrying the last notice of that severity it saw.

## Goals / Non-Goals

**Goals:**

- A panel whose query left out a filter that applies nowhere shows a warning
  icon naming the filter keys and the ad hoc table.
- A filter left out by design (the key is a column of the ad hoc table) stays
  silent.
- The generated SQL, the query result and the error behaviour do not change.

**Non-Goals:**

- Failing the query when a filter is left out. It would block the whole panel,
  and it would also change dashboards whose map is current and which skip
  silently today.
- The query editor's validation bar (`/validate`). It runs the macro without a
  recorder, so it reports nothing; it can opt in later.
- How long column maps are reused. That belongs to the `adhoc-key-list` work
  (PR #287).
- Any change to the filter dropdowns.

## Decisions

### D1. Report a filter that no macro applied and that the ad hoc table lacks

A query reports a key when every `$__adHocFilter` in it left the key out and
the key is not a column of the ad hoc table. A key that one macro applies is
not reported because another macro in the same query skipped it.

- *Alternative: report every skip.* Every panel of a dashboard that reads
  several tables would carry an icon for the other tables' filters.
- *Alternative: report only when the macro's own table is the ad hoc table.*
  The two names would have to be compared through quoting and default-database
  rules, and it would miss panels whose macro filters a CTE or a subquery.

### D2. The frontend sends the ad hoc table next to the filters

`applyTemplateVariables` already adds `filters` to the query it returns. It also
adds `adHocTable`, the `adHocFilterTableName()` value, when there are filters and
the table resolves. The returned query is a copy built for the request, so the
field is never saved in the dashboard. The backend accepts the value only when
it matches `explicitCTEArg`, the pattern already used for the macro's explicit
argument. Otherwise it skips the check, and nothing is reported.

- *Alternative: the backend resolves the table itself.* It receives the
  variable's name in the datasource settings but not its value.

### D3. The wrapper's `QueryData` collects and attaches the notices

The sqlds hooks do not connect: the context that reaches the macro is not the
one `MutateResponse` receives, and `MutateResponse` does not know which query its
frames belong to. So:

1. `HdxSqlDatasource.QueryData` creates a recorder, puts it on the context and
   calls the embedded `QueryData`. That call still runs the query; the wrapper
   adds no query path of its own.
2. `Hydrolix.MutateQuery` puts `req.RefID` on its per-query context.
3. The macro records, against the recorder and refID on its context, each key it
   applied and each key it left out that the ad hoc table lacks.
4. When the embedded `QueryData` returns, the wrapper adds one notice per refID
   to that refID's frames in the response.

The recorder is guarded by a mutex, because sqlds runs each query on its own
goroutine. A missing recorder or refID makes recording a no-op: the
`/interpolate` and `/validate` resources run the macro that way. Each
`QueryData` call creates its own recorder, so a metadata query that re-enters
`QueryData` with a panel's context records into its own recorder, never the
panel's.

- *Alternative: put the recorder on the context in `MutateQueryData` and attach
  in `MutateResponse`, matching frames to queries by frame name.* This would
  leave the wrapper's `QueryData` alone. But `MutateResponse` is given only the
  frames, and matching them by name relies on sqlds details that are not a
  contract. sqlds names a frame after its refID, but the multi-frame format
  builds new frames through `timeseries.LongToMulti`. A time series query that
  returns no rows comes back with no frames at all (`ErrorNoResults` is turned
  into an empty, error-free result), so there is nothing to match.

### D4. One notice per query, on its first frame

Because the panel header keeps one notice per severity, several warnings from
one query would collapse into the last one. The wrapper therefore builds one
notice per refID that lists every key to report:

- Severity `warning`. Inspect `meta`, which opens the frame metadata in the panel
  inspector. No link.
- Text: the keys, the ad hoc table, and the likely causes: the column was
  removed or renamed, or was added after the plugin last read the table's
  columns. Filter values are not included.
- More than five keys are shown as the first five and a count of the rest.
- The notice is appended to the first frame's `Meta.Notices`, creating `Meta`
  when it is nil and keeping what sqlds set there. A response without frames
  gets one empty frame to carry it. A response that carries an error gets no
  notice: the error is what the panel shows.

### D5. The ad hoc table check reuses the per-user column lookup

When the macro leaves a key out, it checks the ad hoc table's columns:

- When the macro's table string equals `adHocTable`, it uses the map it already
  has.
- Otherwise it calls `MetadataProvider.GetKeys` with the query's context and
  headers. That keeps the answer per user under a forwarding credentials mode,
  and reuses an already-fetched map within its lifetime.
- If the lookup fails, the key is not reported and the failure is logged at
  debug level. A diagnostic must not fail a panel.

The check runs only when something was left out, so a dashboard whose filters
all apply issues no extra metadata query.

## Risks / Trade-offs

- [Another warning on the same panel (from a second query, or another source)
  can replace this one in the header, or be replaced by it] → One combined
  notice per query keeps a single query's report whole; the panel inspector
  shows every frame's notices. Proving signal: the e2e reads the header icon's
  text on a single-query panel; a Go test checks two refIDs get separate
  notices.
- [For a name published moments ago, the check reads the same not-yet-refreshed
  map, so the notice says the table lacks a column the dropdown just offered] →
  The text names "added after the plugin last read the table's columns" as a
  cause. Proving signal: a Go test where the column is published after the map
  was filled reports the key until the map is re-read.
- [A panel that names the ad hoc table in other words than `adHocTable` does
  (`FROM logs` under a default database, against `db.logs`) holds a second map
  of the same table, read at its own time. A column added or removed between
  the two reads is left out by the macro and not reported until both maps have
  been read again] → Accepted: that takes at most one map lifetime (one
  minute), and until then the panel shows what it showed before this change.
  D1 already names the cost of comparing the two names through quoting and
  default-database rules. Proving signal: `MetadataProvider: keys cache miss`
  debug lines for both spellings of the table in the Grafana server log.
- [Extra DESCRIBE of the ad hoc table from panels that read other tables] →
  Only when a filter was left out, per user; a successful read is reused within
  the map's lifetime. Proving signal: `MetadataProvider: keys cache miss` debug
  lines in the Grafana server log.
- [A failed read of the ad hoc table is not kept. While that table cannot be
  read, every query that leaves a filter out issues the DESCRIBE again and
  waits for it before its own SQL runs] → Accepted: it takes an ad hoc table
  that cannot be read and a filter left out at once, and then the filter
  dropdowns cannot list its columns either. Simultaneous queries of one user
  share one lookup, the macro's own lookup already behaves this way, and a
  lookup that hangs ends at `keysFlightCeiling` (30 s). Proving signal: an
  `ad hoc filter skip check: cannot read the ad hoc table's columns` debug line
  for each such query in the Grafana server log.
- [A key the user typed (not picked from the list) is reported] → Correct: the
  filter applies to nothing on the dashboard.
- [Attaching notices adds code after sqlds' per-query panic recovery] → The
  attach step only reads the recorder and appends to frames; Go tests cover nil
  `Meta`, no frames, an errored response and a refID with no frames. Proving
  signal: those tests under `-race`.
- [Version skew between frontend and backend] → An older backend ignores the
  unknown `adHocTable` field; a newer backend without it reports nothing. Both
  halves ship in one plugin build.

## Migration Plan

None. No settings or stored data change. Rolling back the plugin version removes
the notices.

## Open Questions

- Should the notice link to the README's ad hoc filter section? Left out for
  now, because a heading change would break the link silently.
- Should `/validate` report the same keys in the query editor? Left for a
  follow-up.
