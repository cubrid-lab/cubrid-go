# CUBRID Go driver architecture — proposed

**Status:** Design proposal (2026-11-07). Not a claim that all features work or are covered by live tests. Parent issue: [#60](https://github.com/cubrid-lab/cubrid-go/issues/60).

**GORM ownership (2026-12-10):** the `gorm-cubrid` ownership proposal in this document is superseded. GORM support stays in this repository as the separate module `github.com/cubrid-lab/cubrid-go/dialector` ([GORM.md](GORM.md)); the parts below that name `gorm-cubrid` are kept as the original proposal.

**Current direction (2026-12):** incremental stabilization of the existing 0.x code, not a rewrite and not a new shared driver layer. There is no 1.0 target or API freeze. Work is ordered by dependency in [`ROADMAP.md`](../ROADMAP.md) ([#141](https://github.com/cubrid-lab/cubrid-go/issues/141)): verified correctness fixes and binding evidence ([#110](https://github.com/cubrid-lab/cubrid-go/issues/110), [#142](https://github.com/cubrid-lab/cubrid-go/issues/142)) come before broad API refactoring, and [#112](https://github.com/cubrid-lab/cubrid-go/issues/112) owns dependency separation. The root module now requires only the standard library; CI enforces it.

**Details:** [DRIVER_CONTRACT.md](DRIVER_CONTRACT.md) is a proposal, not approved yet, for the interfaces, the recovery and retry rules, the value mapping and the verification matrix.

## Foundation: CUBRID semantics, Go interfaces

`cubrid-go` is a pure-Go CAS-protocol driver exposed through Go's `database/sql` and `database/sql/driver`. Its API follows Go `database/sql` conventions rather than a foreign database API or MySQL compatibility layer. The driver itself owns physical CAS transport, while ORM generation remains outside its module's responsibility.

Only CUBRID's documented and live-verified SQL and CAS semantics determine driver behavior. It is reasonable to study other CUBRID connectors for protocol research and differential evidence; use Go standard-library interfaces and errors as the public API design authority.

```text
Go application / GORM             <--- GORM: dialector module (proposal: gorm-cubrid)
        |
database/sql: DB + pool, Rows, Tx, Context
        |
cubrid-go: driver.Conn/Stmt/Rows/Tx
        |
CUBRID session state and CAS binary codec
        |
Broker / CAS / CUBRID
```

## Boundaries and required review

| Layer | Owns | Does not own |
| --- | --- | --- |
| `database/sql` | Pool sizing, reuse, `sql.DB`, `sql.Tx` management | CAS socket protocol, server-side handle validity |
| `cubrid-go` driver | Handshake, request framing, parameter/value mapping, physical session, query handles, error classification | GORM model semantics or migrations |
| `cubrid-go/dialector` module (originally proposed: `gorm-cubrid`) | GORM Dialector, CUBRID SQL clauses, GORM type mapping, schema migrations | Reimplementing CAS I/O or a second pool |

The original proposal made `gorm-cubrid` canonical for future GORM work. That is superseded: the `cubrid-go/dialector` package became its own module in this repository, the import path and API are unchanged, and `gorm-cubrid` is not the owner.

## Go-specific public contract

Review actual interfaces used by Go's `database/sql/driver` (not all optional interfaces are automatically required): `DriverContext`/`Connector`, `Pinger`, `SessionResetter`, `Validator`, `QueryerContext`, `ExecerContext`, `ConnPrepareContext`, `ConnBeginTx`, named-value validation and result-column metadata.

- `context.Context` cancellation must either cancel safely or return an explicit error; protocol framing and session state must remain valid, or the connection must be discarded. A timeout is not proof that the server did not execute a statement.
- `driver.ErrBadConn` must not cause duplicate execution after the request may already have reached the server. A dead connection detected **before** a request is sent can be retired and retried through the standard library as appropriate.
- A connection in a transaction has unique state and handles. No query or cursor may accidentally migrate to a replacement session. Stale statements and rows reject safely after session replacement.
- `*sql.DB` may be used by concurrent goroutines; a physical `driver.Conn` is managed exclusively by `database/sql`. Never introduce hidden shared mutation across sockets.
- Bind and scan contracts must preserve numeric accuracy (especially BIGINT/NUMERIC), time representations, CUBRID collection ordering/duplicates, binary/LOB values, NULLs and server error codes. Any unsupported conversion returns an actionable error, not a guessed substitute.
- `sql.Result.LastInsertId` and `RowsAffected` must report only values actually supported and trustworthy for the statement.

## Connection lifecycle for design verification

```text
uninitialized -> broker handshake -> CAS assigned -> database session ready
                                                  |
                                           request in flight
                                           /        |        \
                                     complete    before-send   ambiguous
                                       |           failure      after-send
                                       v              |              |
                                   reusable      reconnect     report error,
                                                if safe         never replay
```

Explicitly specify how `CHECK_CAS`, broker redirect, session reset, autocommit, prepared statements, open result handles and transaction state interact. Verify these invariants against this driver's current code and observed CUBRID broker responses.

## Testing and release requirements

- Type/codec unit tests, protocol framing fuzz tests, Go race tests (`go test -race ./...`), cancellation/timeout tests, and `database/sql` contract tests.
- Real CUBRID tests with exact versions and observed pass counts, including broker/CAS restart, stale handles, transactions and ambiguous failures. Compare semantically important outcomes with JDBC as an independent reference where justified.
- API documentation and real examples using Go idioms (`context.WithTimeout`, `db.QueryContext`, `defer rows.Close()`, `rows.Err()`).
- No 1.0 release is targeted and no API freeze is planned; releases stay on 0.x. Stability requires evidence. For Go modules, a future breaking v2+ needs a matching `/v2` module/import path. See existing [compatibility issue #57](https://github.com/cubrid-lab/cubrid-go/issues/57).
- The Go driver and the dialector module are versioned independently (`vX.Y.Z` and `dialector/vX.Y.Z` tags); version strings do not replace the tested dependency matrix.

## Follow-up work

- Existing correctness work: [reconnect #20](https://github.com/cubrid-lab/cubrid-go/issues/20), [cancel #39](https://github.com/cubrid-lab/cubrid-go/issues/39), [ErrBadConn #41](https://github.com/cubrid-lab/cubrid-go/issues/41), [stale handles #43](https://github.com/cubrid-lab/cubrid-go/issues/43).
- Establish a CUBRID driver state diagram and a feature/support matrix from the **current** implementation, then file small independent implementation issues only when the gap is verified.
- GORM: [GORM.md](GORM.md) and [RELEASE_PROCESS.md](RELEASE_PROCESS.md#the-gorm-dialector-module).

**Not changed by this proposal:** current driver, runtime contract, GORM imports, module path, dependencies, CI requirements or releases.
