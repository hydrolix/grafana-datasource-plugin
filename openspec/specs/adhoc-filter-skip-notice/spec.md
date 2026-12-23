# adhoc-filter-skip-notice Specification

## Purpose
TBD - created by archiving change adhoc-filter-skip-notice. Update Purpose after archive.
## Requirements
### Requirement: A filter that applies nowhere is reported on the panel

For each query in a `QueryData` request, the plugin SHALL report an ad hoc filter key when both of these hold:

- every `$__adHocFilter` macro in the query left the key out because its table or CTE has no such column, and
- the key is not a column of the dashboard's ad hoc table, as sent in the query's `adHocTable` field.

A key that any macro in the query applied SHALL NOT be reported. The report SHALL NOT change the generated SQL, the query result or the query's error.

#### Scenario: A removed name is reported

- **GIVEN** a query with `adHocTable` `db.logs`, whose columns are `[UA]`
- **AND** the query is `SELECT count() FROM db.logs WHERE $__adHocFilter()` with a filter `{Key: "userAgent", Operator: "=", Value: "x"}`
- **WHEN** `QueryData` runs the query
- **THEN** the macro SHALL expand to `1=1`
- **AND** the query's response SHALL carry one warning notice whose text contains `userAgent` and `db.logs`

#### Scenario: A filter skipped by design stays silent

- **GIVEN** a query with `adHocTable` `db.logs`, whose columns are `[UA]`
- **AND** the query reads `db.other`, which has no `UA`, with a filter on `UA`
- **WHEN** `QueryData` runs the query
- **THEN** the macro SHALL expand to `1=1`
- **AND** the query's response SHALL carry no notice

#### Scenario: A key applied by another macro in the same query is not reported

- **GIVEN** a query with two `$__adHocFilter` macros, one over `db.a`, which has column `k`, and one over `db.b`, which does not
- **AND** the query's `adHocTable` has no column `k`, and the query has a filter on `k`
- **WHEN** `QueryData` runs the query
- **THEN** the query's response SHALL carry no notice

#### Scenario: No usable ad hoc table means no report and no lookup

- **GIVEN** a query with a filter that its macro leaves out
- **AND** the query has no `adHocTable`, or one that does not match the pattern accepted for the macro's explicit argument
- **WHEN** `QueryData` runs the query
- **THEN** the query's response SHALL carry no notice
- **AND** no metadata query SHALL be issued for the ad hoc table

#### Scenario: A failed ad hoc table lookup reports nothing

- **GIVEN** a query whose macro leaves a filter out, and a lookup of the `adHocTable` columns that fails
- **WHEN** `QueryData` runs the query
- **THEN** the query's response SHALL carry no notice
- **AND** the query's frames and error SHALL be what they would be without the check

#### Scenario: A slow ad hoc table lookup does not hold the panel

- **GIVEN** a query whose macro leaves a filter out, and a lookup of the `adHocTable` columns that does not answer
- **WHEN** `QueryData` runs the query
- **THEN** the macro SHALL stop waiting after `adHocCheckTimeout` (3 seconds) and the query SHALL run
- **AND** the query's response SHALL carry no notice

#### Scenario: Filters that all apply cost no lookup

- **GIVEN** a query whose every filter key is a column of the macro's table
- **WHEN** `QueryData` runs the query
- **THEN** no metadata query SHALL be issued for the ad hoc table
- **AND** the query's response SHALL carry no notice

### Requirement: The ad hoc table check uses the per-user column lookup

When the macro leaves a key out and its table string equals `adHocTable`, the check SHALL use the column map the macro already holds. Otherwise the check SHALL read the ad hoc table's columns through `MetadataProvider.GetKeys`, with the query's context and headers, so that under a forwarding credentials mode each user's check reads that user's own column map.

#### Scenario: The macro's own map is reused

- **GIVEN** a query whose macro filters `adHocTable` itself and leaves a key out
- **WHEN** `QueryData` runs the query
- **THEN** exactly one column lookup SHALL be issued for that table

#### Scenario: Two users are checked against their own column maps

- **GIVEN** a datasource in a forwarding credentials mode, and two users whose panels leave the same key out of a table other than `adHocTable`
- **WHEN** each user's query runs
- **THEN** each user's check SHALL read the ad hoc table through a column map keyed to that user

### Requirement: One notice per query, on its first frame

The plugin SHALL attach at most one notice to each query's response. The notice SHALL have severity `warning` and inspect type `meta`. Its text SHALL name the reported keys and the ad hoc table, and SHALL state that the column may have been removed or renamed, or added after the plugin last read the table's columns. It SHALL name at most five keys, followed by the number of keys not named. It SHALL NOT contain filter values.

The notice SHALL be appended to the first frame's `Meta.Notices`, creating `Meta` when it is nil and keeping every field already set. A response with no frames SHALL receive one empty frame that carries the notice. A response that carries an error SHALL receive no notice.

#### Scenario: Several keys share one notice

- **GIVEN** a query that reports the keys `a` and `b`
- **WHEN** `QueryData` returns
- **THEN** the query's frames SHALL carry exactly one notice, whose text contains both `a` and `b`

#### Scenario: More than five keys

- **GIVEN** a query that reports seven keys
- **WHEN** `QueryData` returns
- **THEN** the notice text SHALL name five of the keys and state that 2 more were not applied

#### Scenario: Frame metadata set by sqlds is kept

- **GIVEN** a query that reports a key and returns a frame whose `Meta.ExecutedQueryString` is set
- **WHEN** `QueryData` returns
- **THEN** that frame SHALL carry the notice
- **AND** its `Meta.ExecutedQueryString` SHALL be unchanged

#### Scenario: A time series query with no rows still shows the notice

- **GIVEN** a query that reports a key and returns no frames and no error
- **WHEN** `QueryData` returns
- **THEN** the query's response SHALL contain one empty frame carrying the notice

#### Scenario: An errored query gets no notice

- **GIVEN** a query that reports a key and fails
- **WHEN** `QueryData` returns
- **THEN** the query's response SHALL carry the error and no notice

#### Scenario: Notices stay with their own query

- **GIVEN** a request with queries `A` and `B` that run concurrently, where only `A` reports a key
- **WHEN** `QueryData` returns
- **THEN** `A`'s frames SHALL carry the notice
- **AND** `B`'s frames SHALL carry none

### Requirement: The macro outside `QueryData` reports nothing and fails nothing

Running `$__adHocFilter` without a recorder on its context, as the `/interpolate` and `/validate` resources do, SHALL produce the same SQL as with one and SHALL NOT fail. A `QueryData` call issued while another is running, such as a metadata query on a panel query's context, SHALL record into its own recorder and SHALL NOT add notices to the other call's response.

#### Scenario: The interpolate resource is unaffected

- **GIVEN** SQL with `$__adHocFilter()` and a filter its table does not have
- **WHEN** the `/interpolate` resource expands it
- **THEN** the result SHALL be the SQL produced without this capability, with no error

#### Scenario: A nested metadata query does not take the panel's notices

- **GIVEN** a panel query whose ad hoc table check issues a metadata query through `QueryData`
- **WHEN** both calls return
- **THEN** the metadata query's response SHALL carry no notice
- **AND** the panel query's notice SHALL be on the panel query's response only

### Requirement: The frontend sends the ad hoc table with filtered queries

`applyTemplateVariables` SHALL set `adHocTable` on the query it returns to the resolved, database-qualified ad hoc table when the filter list is not empty and the table variable resolves. Otherwise it SHALL leave `adHocTable` unset. It SHALL NOT modify the query it was given, so the field never reaches the saved dashboard.

#### Scenario: Filters and a resolved table

- **GIVEN** a datasource whose `adHocTableVariable` resolves to `logs`, with default database `db`
- **WHEN** `applyTemplateVariables` is called with one filter
- **THEN** the returned query's `adHocTable` SHALL be the qualified name of `db.logs`
- **AND** the query passed in SHALL have no `adHocTable`

#### Scenario: No filters

- **WHEN** `applyTemplateVariables` is called with an empty filter list
- **THEN** the returned query SHALL have no `adHocTable`

#### Scenario: The table variable does not resolve

- **GIVEN** a datasource whose `adHocTableVariable` names a variable the dashboard does not define
- **WHEN** `applyTemplateVariables` is called with one filter
- **THEN** the returned query SHALL have no `adHocTable`

