## MODIFIED Requirements

### Requirement: `HdxSqlDatasource` wrapper embeds `*sqlds.SQLDatasource`

The plugin SHALL define `HdxSqlDatasource` in `pkg/plugin/hdx_sqlds.go` as a struct that embeds `*sqlds.SQLDatasource` and exposes the embedded pointer's promoted methods (`Dispose`, `GetDBFromQuery`, etc.) without delegation.

The wrapper SHALL define its own `CheckHealth`. For a stored-credential mode it SHALL call the embedded `CheckHealth` and return its result, replacing the message of an error result as the `connection-error-messages` capability requires.

The wrapper SHALL define its own `QueryData`. It SHALL call the embedded `QueryData` exactly once per call, with the request it was given, and SHALL return that call's response and error. The only change it SHALL make to the response is adding the notices the `adhoc-filter-skip-notice` capability requires. It SHALL NOT run queries itself, so `sqlds` remains the only query path.

#### Scenario: Wrapper promotes upstream methods

- **GIVEN** an `*HdxSqlDatasource` value
- **WHEN** any method defined on `*sqlds.SQLDatasource`, other than `CheckHealth` and `QueryData`, is invoked
- **THEN** the call SHALL succeed without a compile-time error or a runtime panic
- **AND** the receiver inside the upstream method SHALL be the embedded `*sqlds.SQLDatasource`

#### Scenario: A healthy stored-credential data source reports the upstream result

- **GIVEN** an `*HdxSqlDatasource` in a stored-credential mode whose cluster answers
- **WHEN** `CheckHealth` is invoked
- **THEN** the result SHALL be the embedded `CheckHealth` result, unchanged

#### Scenario: `QueryData` returns the upstream result when nothing is reported

- **GIVEN** an `*HdxSqlDatasource` and a request whose queries leave no ad hoc filter out
- **WHEN** `QueryData` is invoked
- **THEN** the embedded `QueryData` SHALL be invoked exactly once
- **AND** the response and error SHALL be the embedded call's, unchanged
