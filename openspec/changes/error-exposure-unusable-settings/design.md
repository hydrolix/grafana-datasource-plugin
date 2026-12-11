## Context

`resolveExposeErrors` fills each missing or `null` key of `jsonData.exposeErrors` with its default and keeps every other value, including `0` and `""`. `ErrorExposer.addErrorToVariable` returns early when `enabled`, `variableName`, `maxCount` or `ttl` is falsy. A negative or non-numeric `maxCount` or `ttl` passes that check, and the list the exposer then writes into the URL is cut short (`slice(0, -1)`) or empty (a negative `ttl`, or any non-number).

The config editor shows the switch and the field values from the resolved block. A cleared number field stores `0` (`+""`) and a cleared Variable Name stores `""`. Both show as an empty field next to a switch that is on.

## Goals / Non-Goals

**Goals:**
- One rule for which settings are usable, used by the exposer and the editor.
- The editor tells the admin when its settings record nothing.
- An unusable setting never writes to the URL.

**Non-Goals:**
- Changing the defaults, or how a missing or `null` key resolves.
- Rewriting stored `jsonData`.
- Testing or changing how `maxCount` and `ttl` prune the error list.

## Decisions

### D1. A shared rule names the unusable keys

`unusableExposeErrorsFields(settings)` in `src/defaultConfigs.ts` returns the keys among `variableName`, `maxCount` and `ttl` whose value records nothing. Those are a `variableName` that is not a string or is blank, a `maxCount` that is not a number of 1 or more, and a `ttl` that is not a number above 0. The checks go through `Number()`, so a quoted number from provisioning (`maxCount: "5"`) counts as usable, which it already is at runtime. The exposer returns early when `enabled` is false or the list is not empty. The editor marks each listed field.

### D2. Flag the field, keep the stored value

The editor passes `invalid` and an error message to each listed field's `Field`, the same way the Host and Port fields report a missing value. The message says no errors are recorded until the field is fixed. The switch keeps showing `enabled`, and no input shows the default in place of the stored value. A `0` or non-numeric count or TTL shows as an empty field, the same as a cleared one.

**Alternative considered:** resolve an unusable value to its default, so the editor and the runtime agree with no message. Rejected: the editor shows the resolved values, so clearing a field would snap it back to the default while the admin types. It also reverses the decision, made in HDX-12841, that an explicit `0` or `""` is kept.

## Risks / Trade-offs

- [A data source with a negative or non-numeric count or TTL stops writing its cut-short list] → That list was wrong anyway, and the editor now shows why nothing is recorded. The table-driven test covers negative values end to end.
- [The rule and the exposer's arithmetic drift apart] → The table-driven test sends the same `jsonData` through the editor and a real query error and requires both to agree on whether anything is recorded.
