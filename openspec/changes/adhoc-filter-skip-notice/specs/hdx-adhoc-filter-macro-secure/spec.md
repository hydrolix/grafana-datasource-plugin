## MODIFIED Requirements

### Requirement: `AdHocFilterMacro` returns `1=1` when no applicable filters

When `query.Filters` is empty, the macro SHALL return `1=1`. When filters target keys that are not in the resolved CTE's schema, those filters SHALL be left out of the SQL, and the macro's return value SHALL NOT signal that they were. Whether a left-out filter is reported on the panel is governed by the `adhoc-filter-skip-notice` capability. If no filter survives the drop, the macro SHALL still return `1=1` so the surrounding SQL stays well-formed.

#### Scenario: Empty filter list

- **GIVEN** `query.Filters = []`
- **WHEN** the macro runs
- **THEN** the return SHALL be `("1=1", nil)`

#### Scenario: All filters reference unknown columns

- **GIVEN** filters `[{Key: "ghost", Operator: "=", Value: "v"}]` against a CTE that lacks `ghost`
- **WHEN** the macro runs
- **THEN** the return SHALL be `("1=1", nil)`

#### Scenario: Recording a left-out filter does not change the SQL

- **GIVEN** filters `[{Key: "ghost", Operator: "=", Value: "v"}]` against a CTE that lacks `ghost`
- **AND** a skip recorder and a refID on the macro's context
- **WHEN** the macro runs
- **THEN** the return SHALL be `("1=1", nil)`, the same as without the recorder
