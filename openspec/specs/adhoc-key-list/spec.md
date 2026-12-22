# adhoc-key-list Specification

## Purpose
TBD - created by archiving change adhoc-key-names-expire. Update Purpose after archive.
## Requirements
### Requirement: The ad hoc filter key list for a table is not reused for a minute or longer

The frontend metadata provider SHALL NOT reuse a table's ad hoc filter key list
once one minute (`AD_HOC_KEYS_TTL_MS`) has passed since the DESCRIBE that
produced it was issued; a request after that SHALL issue a new DESCRIBE.
Reading an already-fetched list SHALL NOT extend that minute. Each table's list
SHALL expire on its own schedule. The minute SHALL be measured on a monotonic
clock, so a change to the system clock cannot extend it.

#### Scenario: A name published while the page is open appears after the TTL

- **GIVEN** the key list for table `T` was read at time `t0`, without `userAgent`
- **AND** `userAgent` has since been published on `T`
- **WHEN** the key list for `T` is requested at `t0 + AD_HOC_KEYS_TTL_MS`
- **THEN** a DESCRIBE SHALL be issued and the list SHALL contain `userAgent`

#### Scenario: Each table expires on its own schedule

- **GIVEN** the key list for `A` was read at `t0` and for `B` at `t0 + AD_HOC_KEYS_TTL_MS - 1`
- **WHEN** `A` is requested at `t0 + AD_HOC_KEYS_TTL_MS`
- **THEN** a DESCRIBE SHALL be issued for `A`

### Requirement: Simultaneous requests share one DESCRIBE, and a failed one is not kept

A request SHALL NOT issue a DESCRIBE for a table while one for that table is
in flight; it SHALL receive that DESCRIBE's result instead. A
DESCRIBE that fails SHALL reject every request waiting on it and SHALL NOT be
kept, so the next request issues a new one. A response that arrives after a
newer DESCRIBE for the same table was issued SHALL NOT replace the newer
result.

#### Scenario: Simultaneous requests

- **GIVEN** no key list has been read for `T`
- **WHEN** two requests for `T` are made before the DESCRIBE returns
- **THEN** exactly one DESCRIBE SHALL be issued
- **AND** both requests SHALL receive its list

#### Scenario: A failed re-read is retried

- **GIVEN** the key list for `T` was read more than `AD_HOC_KEYS_TTL_MS` ago
- **AND** the next DESCRIBE for `T` fails
- **WHEN** the key list for `T` is requested
- **THEN** the request SHALL reject
- **WHEN** the key list for `T` is requested again
- **THEN** a new DESCRIBE SHALL be issued

#### Scenario: A late response does not replace a newer one

- **GIVEN** a DESCRIBE for `T` issued at `t0` that is still in flight at `t0 + AD_HOC_KEYS_TTL_MS`
- **AND** a second DESCRIBE for `T` issued at `t0 + AD_HOC_KEYS_TTL_MS`, which returns first
- **WHEN** the first DESCRIBE returns afterwards
- **THEN** a later request for `T` SHALL NOT receive the first DESCRIBE's list

