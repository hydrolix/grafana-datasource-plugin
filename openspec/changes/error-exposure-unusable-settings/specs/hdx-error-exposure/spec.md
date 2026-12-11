## ADDED Requirements

### Requirement: Unusable settings record nothing and are flagged in the editor

One rule SHALL decide which resolved settings are unusable: a `variableName` that is not a string or is blank, a `maxCount` that is not a number of 1 or more, and a `ttl` that is not a number above 0, each compared after `Number()` conversion. With error exposure enabled, the error exposer SHALL NOT write to the URL while any setting is unusable. The config editor SHALL mark each unusable field as invalid, with an error saying that no errors are recorded until it is fixed, and SHALL NOT show the default in place of the stored value. A stored `0` or non-numeric count or TTL shows as an empty field, like a cleared one. For any stored `exposeErrors`, the editor SHALL show error exposure as recording (switch on and no field marked invalid) exactly when a query error is written to the URL on a dashboard that has a variable with the configured name.

#### Scenario: Usable settings are not flagged

- **GIVEN** the resolved defaults, or `exposeErrors: {maxCount: "5"}`
- **WHEN** the rule is applied
- **THEN** no setting SHALL be unusable

#### Scenario: Zero, negative and non-numeric values are unusable

- **GIVEN** `maxCount` of `0`, `-1`, `0.5` or `"abc"`, or `ttl` of `0`, `-5` or `"abc"`
- **WHEN** the rule is applied
- **THEN** that setting SHALL be unusable

#### Scenario: Blank variable name is unusable

- **GIVEN** `variableName` of `""` or `"  "`
- **WHEN** the rule is applied
- **THEN** `variableName` SHALL be unusable

#### Scenario: Unusable setting writes nothing

- **GIVEN** `exposeErrors: {maxCount: -1}` and a dashboard variable named `hdx_query_errors`
- **WHEN** a query error is reported
- **THEN** `locationService.partial` SHALL NOT be called

#### Scenario: Editor flags only the unusable field

- **GIVEN** an existing data source with `exposeErrors: {maxCount: 0}`
- **WHEN** the config editor renders
- **THEN** the switch SHALL be on
- **AND** Max Error Count SHALL show its error
- **AND** Variable Name and Error TTL SHALL show no error

#### Scenario: Editor and runtime agree for the same stored block

- **GIVEN** a stored `exposeErrors` that is missing, `null`, partial, disabled, custom, or holds an unusable value
- **WHEN** the config editor renders it, and a data source with the same `jsonData` reports a query error on a dashboard that has a variable with the configured name
- **THEN** the editor SHALL show recording exactly when `var-<variableName>` is written to the URL
