## MODIFIED Requirements

### Requirement: Query shape `HdxQuery`

The plugin SHALL define a `HdxQuery` type in `pkg/plugin/models` that captures every per-query field the plugin reads from `backend.DataQuery.JSON` or sets at request time. This includes `adHocTable` (JSON `adHocTable`, omitted when empty): the dashboard's ad hoc table, which the frontend sends with a query that carries ad hoc filters.

#### Scenario: `HdxQuery` carries the per-query JSON fields

- **GIVEN** a `backend.DataQuery` with `JSON` containing `rawSql`, `format`, `round`, `querySettings`, `filters`, `adHocTable`, and `meta.timezone`
- **WHEN** the JSON is unmarshalled into a `models.HdxQuery`
- **THEN** every field SHALL be populated; numeric, string, slice, and struct fields SHALL match the input verbatim modulo JSON-decoding conventions
- **AND** the non-JSON fields (`TimeRange`, `Interval`, `Headers`) SHALL be settable by the caller after unmarshal without affecting subsequent re-marshalling

#### Scenario: `HdxQuery` re-marshals to byte-identical JSON for round-trip fields

- **GIVEN** an `HdxQuery` populated from a JSON literal
- **WHEN** the value is re-marshalled via `json.Marshal`
- **THEN** the output SHALL contain every JSON-tagged field with its original value
- **AND** the non-JSON-tagged fields (`TimeRange`, `Interval`, `Headers`) SHALL NOT appear in the output

#### Scenario: A query without filters carries no ad hoc table

- **GIVEN** an `HdxQuery` whose `AdHocTable` is empty
- **WHEN** the value is marshalled via `json.Marshal`
- **THEN** the output SHALL NOT contain an `adHocTable` key
