## 1. Implementation

- [x] 1.1 Add `unusableExposeErrorsFields(settings)` to `src/defaultConfigs.ts`
- [x] 1.2 `src/errors/errorExposer.ts`: return early when `enabled` is false or any setting is unusable
- [x] 1.3 `src/labels.ts`: an error message for Variable Name, Max Error Count and Error TTL
- [x] 1.4 `src/components/ConfigEditor.tsx`: mark each unusable field `invalid` with its error
- [x] 1.5 `README.md`: say that an unusable field records nothing and is marked on the config page

## 2. Unit tests

- [x] 2.1 `defaultConfigs.test.ts`: the rule for usable, zero, negative, fractional, non-numeric, quoted-number and blank values
- [x] 2.2 `ConfigEditor.test.tsx`: a stored custom block shows its values; `maxCount: 0` marks only Max Error Count; the defaults mark nothing; a cleared field stays empty and is marked
- [x] 2.3 `errorExposer.test.ts`: a custom `variableName` is written under its own name and is not matched by a `hdx_query_errors` variable
- [x] 2.4 New table-driven test: the same `jsonData` through the editor and a data source query error; the editor shows recording exactly when `var-<variableName>` is written, with the error message

## 3. E2E

- [x] 3.1 `tests/configEditor.spec.ts`: a data source created through the API with `maxCount: 0` shows the Max Error Count error and no other

## 4. Verification

- [x] 4.1 `npm run typecheck`, `npm run lint`, `npm run test:ci` pass (test count ≠ 0)
- [x] 4.2 `npm run build` produces a clean `dist/`
