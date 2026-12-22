## 1. Query model and frontend

- [x] 1.1 `models.HdxQuery`: add `AdHocTable string` with JSON tag `adHocTable,omitempty`.
- [x] 1.2 Go tests in `pkg/plugin/models`: `adHocTable` unmarshals, round-trips, and is absent from the JSON when empty.
- [x] 1.3 `src/types.ts`: add `adHocTable?: string` to `HdxQuery`.
- [x] 1.4 `applyTemplateVariables` (`src/datasource.ts`): set `adHocTable` from `adHocFilterTableName()` when the filter list is not empty and the table resolves.
- [x] 1.5 Jest: `adHocTable` is set with filters and a resolved table; unset with no filters; unset when the table variable does not resolve; the query passed in is not modified.

## 2. Skip recorder

- [x] 2.1 New file `pkg/plugin/adhoc_skip_notice.go`: a mutex-guarded recorder of applied keys and reportable keys per refID, plus context helpers for the recorder and the refID. Recording with no recorder or no refID on the context does nothing.
- [x] 2.2 `Hydrolix.MutateQuery` (`pkg/plugin/driver.go`): put `req.RefID` on the per-query context it returns.
- [x] 2.3 Go tests: recording from several goroutines under `-race`; recording with no recorder or no refID does not panic and records nothing; `MutateQuery` puts the refID on the context.

## 3. Macro

- [x] 3.1 `AdHocFilterMacro` (`pkg/plugin/macros_adhoc.go`): record every key it applies. For a key it leaves out, check the ad hoc table:
      - use `adHocTable` only when it matches `explicitCTEArg`;
      - use the macro's own map when its table string equals `adHocTable`, otherwise call `GetKeys` with the query's context and headers;
      - record the key as reportable when the ad hoc table lacks it;
      - when the lookup fails, log at debug level and record nothing.
      The returned SQL does not change.
- [x] 3.2 Go tests:
      - a removed name is recorded as reportable;
      - a key on the ad hoc table but not the macro's table is not;
      - an invalid or missing `adHocTable` issues no lookup;
      - a failed lookup records nothing and leaves the SQL unchanged;
      - when every filter applies, no lookup is issued (count calls on the fake datasource);
      - when the macro filters the ad hoc table itself, exactly one column lookup is issued;
      - two forwarded users (`forwardedHeaders`) each read their own map;
      - a name missing from the already-fetched map is reported even after the fake table gains it;
      - every case returns the same SQL as with no recorder.

## 4. Wrapper `QueryData` and notices

- [x] 4.1 `HdxSqlDatasource.QueryData` (`pkg/plugin/hdx_sqlds.go`): create a recorder per call, call the embedded `QueryData` once with the request unchanged, then attach notices per refID. Update the struct's doc comment, which says `QueryData` is promoted.
- [x] 4.2 Notice building:
      - one `warning` notice per refID, inspect type `meta`;
      - only keys no macro in the query applied;
      - the text names at most five keys plus a count of the rest, the ad hoc table, and the possible causes, and never filter values;
      - append it to the first frame's `Meta` (creating `Meta` if nil), or to one new empty frame when there are none;
      - skip responses that carry an error.
- [x] 4.3 Go tests:
      - two concurrent queries, where the notice lands only on the query that reported;
      - a key applied by one macro and skipped by another in the same query is not reported;
      - several keys share one notice, and seven keys show five plus "2 more";
      - `Meta.ExecutedQueryString` is kept;
      - no frames gives one empty frame with the notice;
      - an errored response gets no notice;
      - a nested metadata `QueryData` during a panel query takes no notice;
      - with nothing to report, the response equals the embedded call's and that call ran once;
      - the `/interpolate` resource returns the same SQL as before.

## 5. E2E

- [x] 5.1 Playwright spec `tests/adHocSkipNotice.spec.ts`. The test creates its own tables; the dashboard's ad hoc table variable points at one of them.
      - A panel on that table with a filter whose key the table lacks shows a warning icon in its header. Hovering it shows the key and the table.
      - A panel on a second table, with a filter on a column only the ad hoc table has, shows no icon.
      - Both panels' row counts match the unfiltered counts, so the SQL is unchanged.
      - Use preset filters in the dashboard JSON for these two cases, so they do not depend on how long column maps are reused.
      - A third case drops an ALIAS column with the dashboard open: the filter applies, then, once the backend's key map is read again (up to a minute), it is left out and the panel warns. This is the removal case #287's design names.
- [x] 5.2 Find the panel-header notice locator with the `e2e-dev` skill, and run the new spec locally once before relying on PR CI.

## 6. Docs, gates and archive

- [x] 6.1 README, "Ad hoc filters": describe the warning, when it appears, and that filters skipped by design on dashboards that read several tables stay silent.
- [x] 6.2 Quality gates: `npm run typecheck`, `npm run lint`, `npm run test:ci` (non-zero count), `go vet ./...`, `golangci-lint run`, `go test -race ./...`, and a clean `npm run build`.
- [ ] 6.3 Archive `connection-error-messages` before this change (#318 does; tick once it merges): both modify the `hdx-sqlds-wrapper` requirement, and this delta carries its `CheckHealth` text.
