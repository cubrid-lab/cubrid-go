# Roadmap

> **Last updated**: 2026-12-10
>
> Current release line: 0.x. This roadmap is ordered by dependency, not by version number. Execution order and rationale are tracked in [#141](https://github.com/cubrid-lab/cubrid-go/issues/141).

## Direction

- **Native CAS driver.** `cubrid-go` is a pure-Go CUBRID CAS driver behind `database/sql`. CUBRID server behavior, verified against a live server, is the correctness oracle.
- **Standard-library-only core.** The root module depends only on the Go standard library, and CI fails if it requires any other module. GORM lives in its own module ([#112](https://github.com/cubrid-lab/cubrid-go/issues/112)).
- **Separate GORM ownership.** GORM support is owned by this repository as the separate module `github.com/cubrid-lab/cubrid-go/dialector` (see [`docs/GORM.md`](docs/GORM.md)). New GORM work happens here. The standalone [`gorm-cubrid`](https://github.com/cubrid-lab/gorm-cubrid) repository gets maintenance only (maintainer decision, 2026-12-29).
- **Verified compatibility.** A CUBRID version or feature is described as supported only with live-server evidence for it. A passing CI run on one server version is not evidence for other versions ([#63](https://github.com/cubrid-lab/cubrid-go/issues/63)).
- **Incremental 0.x releases.** Fixes and features ship as 0.x releases behind the release gate. There is no 1.0 target, no API freeze and no performance-parity commitment. Exported symbols and the module path are preserved; any unavoidable change goes through [`docs/RELEASE_POLICY.md`](docs/RELEASE_POLICY.md) with migration notes.

Each item below is tied to an existing issue. An item is done when its issue's acceptance evidence exists, not when a version number is reached.

## Tracks, in dependency order

### 1. Verification baseline and release gate

| Item | Issue |
| --- | --- |
| Make CUBRID 11.4 the single default live-test server in ordinary CI | [#76](https://github.com/cubrid-lab/cubrid-go/issues/76) |
| Skip costly database jobs for documentation-only pull requests | [#58](https://github.com/cubrid-lab/cubrid-go/issues/58) |
| Require a verified CUBRID matrix before any release; narrow the support claim where it is unverified | [#63](https://github.com/cubrid-lab/cubrid-go/issues/63) |
| Plan real-CUBRID and JDBC semantic verification | [#72](https://github.com/cubrid-lab/cubrid-go/issues/72) |

### 2. Wire correctness and error fidelity

Open correctness PRs (#103, #123, #131, #132) are reviewed first; their issues stay open until the fix is verified.

| Item | Issue |
| --- | --- |
| Validate sizes and counts in CAS replies | [#102](https://github.com/cubrid-lab/cubrid-go/issues/102) |
| Consume the declared cell size when decoding rows | [#105](https://github.com/cubrid-lab/cubrid-go/issues/105) |
| Preserve collection kinds (SET/MULTISET/SEQUENCE) | [#104](https://github.com/cubrid-lab/cubrid-go/issues/104) |
| Classify errors by CAS/DBMS indicator and make `errors.As` reach `*CubridError` | [#109](https://github.com/cubrid-lab/cubrid-go/issues/109) |
| Return LOB content rather than the raw locator | [#115](https://github.com/cubrid-lab/cubrid-go/issues/115) |
| Bound row fetch and transaction completion after context cancellation | [#87](https://github.com/cubrid-lab/cubrid-go/issues/87) |
| Honor or reject `sql.TxOptions`; restore the DSN autocommit mode after a transaction | [#106](https://github.com/cubrid-lab/cubrid-go/issues/106), [#107](https://github.com/cubrid-lab/cubrid-go/issues/107) |
| Reject out-of-range DSN ports | [#121](https://github.com/cubrid-lab/cubrid-go/issues/121) |

### 3. Statement execution

| Item | Issue |
| --- | --- |
| Reuse prepared handles instead of re-parsing on every call | [#110](https://github.com/cubrid-lab/cubrid-go/issues/110) |
| Verified typed binding for parameterized direct queries (follows verified function-code behavior; distinct from handle reuse) | [#142](https://github.com/cubrid-lab/cubrid-go/issues/142) |

### 4. Module boundaries

| Item | Issue |
| --- | --- |
| Separate the GORM dialector from the root module; narrow the public API only through deprecation and a reviewed migration; the exported protocol code is internal during 0.x and changes with a line in the release notes | [#112](https://github.com/cubrid-lab/cubrid-go/issues/112) |
| Verify current Go module imports and the legacy-path migration | [#71](https://github.com/cubrid-lab/cubrid-go/issues/71) |

This track can proceed independently of tracks 2 and 3 once compatibility has been reviewed.

### 5. `database/sql` surface and data types

| Item | Issue |
| --- | --- |
| Implement the missing, bounded `database/sql/driver` interfaces | [#113](https://github.com/cubrid-lab/cubrid-go/issues/113) |
| Define CUBRID value and result mapping for Go | [#70](https://github.com/cubrid-lab/cubrid-go/issues/70) |
| Return time-zone temporal types as values, not raw wire bytes | [#108](https://github.com/cubrid-lab/cubrid-go/issues/108) |
| `LastInsertId` without an extra round trip or a stale id | [#111](https://github.com/cubrid-lab/cubrid-go/issues/111) |
| Opt-in broker TLS: [options, guarantees and evidence](docs/TLS_TRANSPORT.md) | [#143](https://github.com/cubrid-lab/cubrid-go/issues/143) |

### 6. Design record

| Item | Issue |
| --- | --- |
| Driver architecture around `database/sql` contracts ([`docs/GO_NATIVE_DRIVER_DESIGN.md`](docs/GO_NATIVE_DRIVER_DESIGN.md)) | [#60](https://github.com/cubrid-lab/cubrid-go/issues/60) |
| Driver interfaces and ownership; CAS recovery and no-replay | [#68](https://github.com/cubrid-lab/cubrid-go/issues/68), [#69](https://github.com/cubrid-lab/cubrid-go/issues/69) |

## Compatibility

- Go: the module declares `go 1.21`; CI currently tests 1.21 and 1.22.
- CUBRID: the previously advertised range 10.2 to 11.4 is not verified as a whole. What was verified for a release is stated in its release notes (for example [`docs/releases/v0.3.0.md`](docs/releases/v0.3.0.md)); ordinary CI coverage is tracked in [#76](https://github.com/cubrid-lab/cubrid-go/issues/76) and release-level coverage in [#63](https://github.com/cubrid-lab/cubrid-go/issues/63).
