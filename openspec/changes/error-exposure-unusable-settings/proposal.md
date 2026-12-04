## Why

With error exposure on, a Variable Name that is empty, or a Max Error Count or Error TTL of `0`, makes the error exposer record nothing, while the config page shows the switch on and gives no sign of a problem (HDX-12841 follow-up). An admin gets there by clearing a field in the editor, which stores `0` or `""`, or through provisioning and the HTTP API. This is the same mismatch between the editor and the runtime that HDX-12841 fixed for missing keys. A negative or non-numeric count or TTL is worse: the exposer writes a cut-short or empty error list into the URL.

## What Changes

- One rule decides whether the stored Variable Name, Max Error Count and Error TTL are usable. The error exposer and the config editor both use it.
- With error exposure on, the error exposer records nothing when any of the three is unusable. That is today's behaviour for `0` and `""`. A negative or non-numeric count or TTL now also records nothing, where before it wrote a cut-short or empty list into the URL.
- The config editor marks each unusable field with an error that says no errors are recorded until it is fixed. The stored values and the switch are unchanged, and typing into the fields works as before.
- Unit coverage for the rule, the editor and the exposer, a table-driven test that feeds the same `jsonData` to the editor and to a data source query error, and Playwright e2e coverage for the editor's error.

Not breaking for Grafana 11.x dashboards: a data source whose settings worked keeps working unchanged.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `hdx-error-exposure`: adds the rule for usable settings, which the runtime and the editor share.

## Impact

- `src/defaultConfigs.ts`: the shared rule.
- `src/errors/errorExposer.ts`: the early return uses the rule.
- `src/components/ConfigEditor.tsx` and `src/labels.ts`: the field errors.
- Unit tests in `src/`, a new table-driven test, and an e2e in `tests/configEditor.spec.ts`.
- `README.md`: the Error Exposure field list.
- No backend change.
