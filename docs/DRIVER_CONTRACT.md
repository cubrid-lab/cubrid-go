# Driver contract: interfaces, recovery, values and verification

**Status:** Accepted on 2026-12-29 by the maintainer (@yeongseon) in [#176](https://github.com/cubrid-lab/cubrid-go/pull/176). A change to a rule on this page needs a pull request that says so. The page changes no code; section 6 lists what the code does not do yet. Parent: [#60](https://github.com/cubrid-lab/cubrid-go/issues/60). It covers [#68](https://github.com/cubrid-lab/cubrid-go/issues/68) (interfaces and ownership), [#69](https://github.com/cubrid-lab/cubrid-go/issues/69) (recovery and retry), [#70](https://github.com/cubrid-lab/cubrid-go/issues/70) (values) and [#72](https://github.com/cubrid-lab/cubrid-go/issues/72) (verification).

"Exists" means the code is on `main`. "Live" means a test in this repository checks it against a real CUBRID server; CI runs those tests on CUBRID 11.4 for every pull request that changes more than documentation. The manual [release preflight](RELEASE_PROCESS.md#3-preflight-and-merge) runs them on 10.2, 11.0, 11.2 and 11.4. A test that is only named as "missing" has not been written.

## 1. Who owns what

| State | Owner |
|:------|:------|
| Pool size, connection reuse, when to retry on another connection | `database/sql` |
| One physical CAS session: socket, `CAS_INFO`, autocommit mode, isolation level | `conn`, under `conn.mu` |
| Prepared handle and the rows that still fetch with it | `stmt`, valid for one session generation |
| Server cursor position and buffered rows | `rows`, valid for one session generation |
| Transaction end and restoring autocommit and isolation | `tx` |
| Retrying a whole transaction or a statement with an unknown outcome | the application |

The driver keeps no pool of its own and never moves a statement, a cursor or an open transaction to another session.

## 2. `database/sql/driver` interfaces

Implementing an interface promises only what the "Contract" column says.

| Interface | State | Contract | Compatibility effect of adding or changing it |
|:----------|:------|:---------|:----------------------------------------------|
| `Driver` | exists | `Open` parses the DSN and opens one session. `database/sql` uses `DriverContext` instead | none |
| `DriverContext`, `Connector` | exists | the DSN is parsed once, and `sql.Open` returns a DSN error itself. The context of `Connect` bounds the dial and the handshake. `NewConnector` takes a typed `Config` | adding a `Config` field is additive |
| `Conn`, `ConnPrepareContext` | exists | `PREPARE` on this session; cancel retires the session. A text with several statements is refused before anything is sent | accepting more texts later is additive |
| `ConnBeginTx` | exists | default, read committed and repeatable read; every other option is an error before anything is sent | accepting more levels later is additive |
| `QueryerContext`, `ExecerContext` | exists | values are bound, never written into the SQL text. With arguments, a text with several statements is refused before anything is sent, because `EXECUTE` would run only the first ([rules and limits](API_REFERENCE.md#several-statements-with-arguments)) | accepting more texts later is additive |
| `Pinger` | exists | one `GET_DB_VERSION` round trip; `driver.ErrBadConn` when the session is unusable | none |
| `Validator` | exists | `false` once the session was retired, and while it has an open transaction with autocommit off. `database/sql` asks when a caller gives the connection back, and then closes it | see `SessionResetter` |
| `SessionResetter` | exists | the same answer as `Validator`, as `driver.ErrBadConn`, when the next caller takes the connection. Neither sends anything: both go by the `CAS_INFO` of the last reply | **changes behavior with `autocommit=false`**: work that a call on `*sql.DB` leaves open is rolled back. A program can have relied on a later `Commit` of the same session ([below](#a-session-with-an-open-transaction)) |
| `StmtExecContext`, `StmtQueryContext` | exists | as for the connection | none |
| `NamedValueChecker` | needs proof ([#113](https://github.com/cubrid-lab/cubrid-go/issues/113)) | would allow types that `database/sql` rejects today, for example `uint64` above the BIGINT range as an exact error, or a decimal type | could change which Go types are accepted, so it needs its own decision |
| Named parameters (`sql.Named`) | unsupported | an error before anything is sent | none |
| `Rows`, `RowsColumnTypeDatabaseTypeName` | exists | names as the server sends them | none |
| `RowsColumnTypeLength`, `...Nullable`, `...PrecisionScale`, `...ScanType` | exists | unknown is reported as unknown, never guessed; a `NOT NULL` column in a statement with a join or `WITH ROLLUP` is unknown | none |
| `RowsNextResultSet` | unsupported | a query without arguments whose text holds several statements returns the first result | adding it later is additive |
| `Result` | exists | `RowsAffected` is the server's count. `LastInsertId` is the first key that this `INSERT` generated, 0 if it generated none, and usually an error if the driver cannot tell. For a view, or a table that the user cannot read, it can be the id of an earlier `INSERT` ([rules and limits](API_REFERENCE.md#lastinsertid)) | none |

### A session with an open transaction

With `autocommit=false`, every statement outside a `*sql.Tx` leaves a transaction open. Such a session does not go back to the pool: the next caller would continue the transaction, and its `Commit` would commit work that is not its own.

- **The session is closed, and the server rolls its work back.** The next caller gets another session. `TestPoolDropsSessionWithOpenTransaction`, live `TestPoolDropsSessionWithOpenTransactionIntegration`.
- **`Validator` decides, not `SessionResetter` alone.** `database/sql` calls `ResetSession` only when the next caller takes the session. Until then the transaction would hold its locks. With a full pool, a waiting caller that is handed three such sessions in a row gets `driver.ErrBadConn` as its result (`TestWaitingCallersGetNewSession` fails that way without the check in `Validator`). `ResetSession` covers a session that reports a transaction only after it went back, because a statement was closed on it.
- **`sql.Conn` and `sql.Tx` keep their session.** `database/sql` asks only when the caller gives the connection back, so a transaction can stay open on purpose between the statements of one `sql.Conn` (`TestConnKeepsItsOpenTransaction`). `Conn.Close` with an open transaction rolls it back.
- **Autocommit on: nothing changes.** `CAS_INFO` can report a transaction there too, for example after rows that were closed early. It holds no uncommitted work, and refusing the session would only cost a connection.

The contract first asked for a proof that no caller relies on a transaction left open. **There is no such proof, and there are programs that do rely on it.** The maintainer (@yeongseon) accepted the change without it on 2026-12-30 in [#204](https://github.com/cubrid-lab/cubrid-go/pull/204), on the condition that the upgrade notes of the next release name it. With `autocommit=false` and one caller at a time, the pool hands out the same session again and again. So `db.Exec("CREATE TABLE ...")`, or GORM's `AutoMigrate`, followed by any committed transaction kept its work. Now it is rolled back. A single `Exec` reports no error; an `AutoMigrate` can fail at its next statement, because the table that it has just created is gone. Such a program must use a `*sql.Tx`, one `sql.Conn`, or `autocommit=true`.

It also costs connections: with `autocommit=false`, each statement outside a transaction, a `SELECT` too, opens a new session.

## 3. Session states and recovery

`CAS_INFO[0]` tells whether the session has an open transaction. "Out of transaction" does not mean that the session is gone.

```text
            connect ok                    request sent, reply complete
  (none) ----------------> READY <-----------------------------------+
     ^                      |  \                                      |
     |                      |   \ out of transaction: CHECK_CAS       |
     |  handshake failed    |    \ no answer -> reconnect -> READY(n+1)|
     |                      v                                         |
     +------------------ IN FLIGHT -----------------------------------+
                            |
                            | cancel, timeout, lost or malformed reply,
                            | partial write, rejected END_TRAN
                            v
                         RETIRED (never reused; IsValid is false)
```

Every reconnect starts a new generation. A handle or cursor from an earlier generation is never sent, because the new session may use the same number for something else.

| Trigger | Was the SQL run? | Error the caller sees | Retry | Session afterwards | Evidence |
|:--------|:-----------------|:----------------------|:------|:-------------------|:---------|
| Context canceled or past its deadline while a new connection dials or shakes hands | no | the context's error | safe | none: the socket is closed | `TestConnectStopsWithItsContext`, `TestConnectWithEndedContextDialsNothing` |
| Probe before a request fails, no open transaction | no | none: the driver reconnects and then sends | done by the driver, once | new generation | `TestCheckReconnectReconnectsWhenProbeFails`, `TestReplayConnectionLostBeforeSend` |
| The reconnect itself fails | no | the dial or handshake error | safe | retired | `TestCanceledReconnectHandshakeRetiresConn` |
| Socket dies before one byte of the request was accepted | no | `driver.ErrBadConn` | done by `database/sql` | retired | `TestRoundTripWriteFailureClassifiesByAcceptedBytes` |
| A text with several statements, with arguments or in `Prepare` | no | `*ProgrammingError`, "nothing was executed" | run each statement in a call of its own | unchanged, also an open transaction | `TestSeveralStatementsAreRefused`, `TestSeveralStatementsThroughDatabaseSQL`, live `TestSeveralStatementsIntegration` |
| Write stops part way | unknown | `*OperationalError`, "execution outcome unknown" | **never automatic** | retired | same test |
| Reply lost after the request was sent, for example an `INSERT` | unknown | `*OperationalError`, "execution outcome unknown" | **never automatic** | retired | `TestRoundTripReadFailureAfterSentInsertMustNotBeRetried`, `TestDirectExecLostReplyIsNotReplayed`, `TestReplayConnectionLostAfterSend` |
| Malformed reply | unknown | an error that says "malformed CAS reply". It adds "execution outcome unknown" only for a frame length that is not possible, not for a body that does not parse | **never automatic** | retired | `TestMalformedRepliesRetireConnection` |
| Context canceled or past its deadline while a reply is awaited | unknown | the context's error | **never automatic** | retired | `TestPreparedPathsRetireConnOnCancel`, `TestDirectPathsRetireConnOnCancel` |
| Context already over before the request | no | the context's error | safe | unchanged | `TestPreparedPathsAlreadyCanceledSendNothing` |
| Reply arrived, then the context ended | yes | none: the result is returned (for `CALL` and for the key of an `INSERT`, see below) | not needed | unchanged | `TestReplyThatArrivedWinsOverLateCancel` |
| `CALL` or `EVALUATE` ran, then reading its value or its `COMMIT` failed, was canceled or timed out | yes; with autocommit on, whether its work was committed is unknown | "the CALL ran, but ..."; it wraps the context's error when the context ended, and is never `driver.ErrBadConn` | **never automatic** | retired, except when only the value is missing from a complete reply | `TestCallFailureAfterItRanIsReportedOnce`, `TestCallInterruptedAfterItRan`, `TestCallWithoutItsAnnouncedValueIsAnError` |
| A later statement in the text of a `CALL` or `EVALUATE` made the server commit before it replied | yes, and committed | `Exec`: none. `Query`: `rows.Next` returns an error that says that the work is committed and the value is not available | **never** | unchanged | `TestCallInCommittedBatch`, live `TestCallBatchIntegration` |
| `INSERT` ran, then reading its generated key failed, was canceled or timed out | yes | none from `Exec`; `LastInsertId` returns the error, which is never `driver.ErrBadConn` | **never** run the `INSERT` again. In a transaction, its work is lost with the session | retired, except after a server error in a complete reply | `TestInsertLookupFails`, `TestInsertLookupNotSent` |
| A text with several statements ran, then the `COMMIT` that the driver sends failed | yes; whether the work was committed is unknown | "the statements ran, but committing them ..." from `Exec`, or for a query from `Query`, `rows.Next` or `rows.Close`; never `driver.ErrBadConn` | **never automatic** | retired | `TestAutocommittedTextWhoseCommitFails`, `TestQueryTextReportsAFailedCommit` |
| Server error in a complete reply | failed on the server | the server's error | the application decides | unchanged | `TestDirectExecServerErrorIsNotRetried` |
| `CAS_ER_STMT_POOLING` for a prepared handle | no | none if the driver can prepare it again and the second run works. Otherwise the error of that step, also when it is `CAS_ER_STMT_POOLING` again | done by the driver, once | unchanged | `TestPreparedExecReprepareOnStmtPooling`, live `TestIntegrationStmtPoolingErrorDoesNotConsumeSerial` |
| Prepared statement from an earlier generation | no | `driver.ErrBadConn`, or an explicit error while the connection has open rows | done by `database/sql` in the first case | unchanged | `TestStalePreparedStmtIsNotSentOnNewSession`, `TestStaleStatementDoesNotBlockPinnedConnWithOpenRows` |
| Rows from an earlier generation need another `FETCH` | the query ran before | `*OperationalError`; the rows already read stay valid | run the query again | unchanged | `TestStaleResultSetIsNotFetchedOnNewSession` |
| Connection lost inside a transaction | statements so far are rolled back by the server | the error of the request that noticed | the application repeats the whole transaction | retired | live `TestConnectionLostInTransactionIntegration` |
| Reply to `COMMIT` lost | unknown | `*OperationalError`, never success and never `ErrBadConn` | **never automatic**; check the data first | retired | `TestEndTranIsBoundedByTimeout`, live `TestLostCommitIntegration` |
| A session with `autocommit=false` goes back to the pool with an open transaction | yes, but not committed | none | not needed | closed; the server rolls the work back | `TestPoolDropsSessionWithOpenTransaction` |
| `COMMIT` or `ROLLBACK` rejected | unknown | the server's error | **never automatic** | retired | `TestTxEndRejectedRetiresConn` |

Two rules follow from the table and must survive any refactoring:

1. `driver.ErrBadConn` means "not executed". No request that may have run SQL returns it. `Ping` can return it after its request was sent, because `GET_DB_VERSION` changes nothing.
2. The driver itself tries again in only two cases, once each: it reconnects after a failed probe, before the request is sent, and it prepares a statement again after `CAS_ER_STMT_POOLING`, which means that the statement did not run. Any other automatic attempt comes from `database/sql`. It happens only after `driver.ErrBadConn`, and there can be more than one.

Outside a transaction, a reconnect loses session state that the application set with SQL, such as user variables (`SET @v = ...`), system parameters and `LAST_INSERT_ID()`. The driver restores only what it set itself: autocommit and the isolation level of an open `BeginTx`. Code that relies on session state should use `sql.Conn` and handle its loss.

Earlier issues map as follows and stay closed: reconnect [#20](https://github.com/cubrid-lab/cubrid-go/issues/20), cancellation [#39](https://github.com/cubrid-lab/cubrid-go/issues/39), `ErrBadConn` [#41](https://github.com/cubrid-lab/cubrid-go/issues/41), stale handles [#43](https://github.com/cubrid-lab/cubrid-go/issues/43).

## 4. Values

Observed on CUBRID 11.4.7 with the driver at `c1c5353`, session time zone UTC. The rows for the zero date and for `CALL` describe later changes ([#177](https://github.com/cubrid-lab/cubrid-go/pull/177), [#181](https://github.com/cubrid-lab/cubrid-go/pull/181)). "Test" names the live test, if there is one.

### Reading

| CUBRID type | Go value | Rule | Test |
|:------------|:---------|:-----|:-----|
| `SMALLINT`, `INTEGER`, `BIGINT` | `int64` | exact over the whole range | `TestSmallestAndLargestValuesIntegration` |
| `FLOAT`, `DOUBLE`, `MONETARY` | `float64` | `FLOAT` has 24 bits: 16777217 reads as 16777216, already rounded by the server | `TestSmallestAndLargestValuesIntegration`; `MONETARY`: `TestRemainingValuesIntegration` |
| `NUMERIC` | `string` | exact, all 38 digits and trailing zeros; never `float64` | `TestDirectBindingIntegration` |
| `CHAR`, `NCHAR` | `string` | padded with spaces to the declared length, as stored | `TestSmallestAndLargestValuesIntegration`; `NCHAR`: `TestRemainingValuesIntegration` |
| `VARCHAR`, `NCHAR VARYING` | `string` | UTF-8 as sent; an empty string is not `NULL` | `TestPreparedBindingIntegration` |
| `BIT`, `BIT VARYING` | `[]byte` | left aligned: `B'101'` reads as `0xA0`. The bit length is not in the value | `TestSmallestAndLargestValuesIntegration` |
| `ENUM` | `string` | the label, not the index | `TestSmallestAndLargestValuesIntegration` |
| `JSON` | `string` | JSON text; the type name is `VARCHAR` | the text: `TestJSONValuesIntegration`; missing for the type name |
| `DATE` | `time.Time`, midnight UTC | a calendar date, not an instant | `TestSmallestAndLargestValuesIntegration` |
| `TIME` | `time.Time` on 0000-01-01 UTC | only the clock fields have meaning | `TestSmallestAndLargestValuesIntegration` |
| `DATETIME`, `TIMESTAMP` | `time.Time` in UTC | the fields that the server sends. For `TIMESTAMP` these are in the session time zone, so the instant is right only when that is UTC | `TestSmallestAndLargestValuesIntegration`; `TestSessionTimeZoneIntegration` in a session at +09:00 |
| `DATETIMETZ`, `DATETIMELTZ`, `TIMESTAMPTZ`, `TIMESTAMPLTZ` | `time.Time` with its zone | the instant and the offset or region | `TestIntegrationTimeZoneTypes` |
| zero date (`0000-00-00`) in any type above that has a date | error that names the column | `time.Time` has no such value, and its own zero value is a valid CUBRID date. `NULLIF(column, DATE'0000-00-00')` reads it as `NULL` | `TestZeroDateIntegration` |
| `BLOB`, `CLOB` | error | never the locator. `BLOB_TO_BIT` and `CLOB_TO_CHAR` read the content | `TestIntegrationLOBScanFailsAndConversionWorks` |
| `SET`, `MULTISET`, `SEQUENCE` | error that names the column | never a guessed list. A later decoder must keep duplicates and order | `TestCollectionColumnsIntegration` |
| `NULL` | `nil` | never a zero value | `TestPreparedBindingIntegration` |
| value of `CALL` or `EVALUATE` | one row with one column; the Go type depends on the value | `OUT` parameters are not supported | `TestCallIntegration` |

An error for one value ends that result set, because `database/sql` closes the rows. The later rows are not read, even if the program does not need the column. The connection stays usable for other queries.

### Collections

`SET`, `MULTISET` and `SEQUENCE` stay an error until a decoder exists. The mapping for that decoder:

- `Scan` into `string` or `any` gives a CUBRID literal, for example `{1, 2, 2}` or `{'it''s', NULL}`. `database/sql` has no list type, and this text can be used in SQL again.
- An exported type that implements `sql.Scanner` gives the kind and the elements as Go values, with the rules of the table above.
- `SEQUENCE` keeps its order. `MULTISET` keeps duplicates. For `SET` and `MULTISET` the order is the server's and means nothing.
- A `NULL` element is not the same as a missing element, and a `NULL` collection is not the same as `{}`.
- Binding a collection stays an error until it has the same tests. Today the server refuses a string for a collection column.

### Binding

| Go value | Sent as | Rule |
|:---------|:--------|:-----|
| `int64` | `BIGINT` | too large for the column: the server refuses it |
| `uint64` above the `BIGINT` range | not sent | `database/sql` refuses it |
| `float64` | `DOUBLE` | NaN and infinity are errors. The server rounds 1.5 to 2 for an integer column |
| `string` | `VARCHAR` | the way to pass an exact `NUMERIC`. Too long or not convertible: the server refuses it |
| `[]byte` | `BIT VARYING`, or an empty string when the length is 0 | |
| `bool` | `SMALLINT` 0 or 1 | reads back as `int64` |
| `time.Time` | `DATETIME` in UTC, cut to milliseconds | years 1 to 9999 only |
| `nil` | `NULL` | |

The server compares a bound value by its type, and the result can differ from the same value written into the SQL. Two cases change the rows that match without an error. The official JDBC driver gives the same results. `TestComparisonsWithArgumentsIntegration` checks the forms that work.

- On CUBRID 11.0 and later, a `CHAR(n)` column with a list of two or more bound strings that are shorter than n: `c IN (?, ?)` matches no row, and `c NOT IN (?, ?)` matches every row. `c = ?` works.
- A `FLOAT` column with a bound `float64`: `f = ?` with 1.1 matches no row, because the stored 1.1 has fewer digits.

Two consequences of the UTC rule need care, and both are observed behavior:

- 28 February 01:02 in Seoul, bound to a `DATE` column, is stored as **27 February**. For a calendar date, pass a string such as `2026-02-28` or a `time.Time` built in UTC.
- A `DATETIMETZ` column receives the right instant only if the session time zone is UTC, and the original zone is not kept.

### Compatibility

These are the changes that would alter what `Scan` returns. Each needs its own issue, a pull request title with `!` (`feat!:` or `fix!:`), migration notes in the description and a minor release in 0.x. Release Please writes the changelog entry from the title:

- content instead of an error for `BLOB`, `CLOB` and collections (additive for callers that handle the error)
- anything that changes the time zone rule for `time.Time`

## 5. Verification

A test counts as evidence for a server version only if it ran SQL on that version and asserted a result. CI already fails when no integration test passed or one was skipped.

**Environment to record with every result:** the driver commit or tag, `go version`, `SELECT version()`, the image digest and the time zone of the session.

### Matrix

"Blocks" means a release candidate cannot ship while the case fails or did not run.

| Area | Case and expected result | State | Release |
|:-----|:-------------------------|:------|:--------|
| Run guard | at least one integration test passed, none skipped | in CI and in the release preflight | blocks |
| Statements | insert, update, delete, select with bound values; `RowsAffected` equals the rows changed | live: `TestRowsAffectedIntegration` | blocks |
| Prepared handles | reuse with other values; two open result sets; close while rows are open | live | blocks |
| Values | every row of section 4 as a round trip, with `NULL`, the smallest and the largest value | live: `TestSmallestAndLargestValuesIntegration`, `TestRemainingValuesIntegration`, `TestJSONValuesIntegration`, `TestSessionTimeZoneIntegration`, and `TestLongValuesIntegration` for values up to 4 MiB. Missing: longer values | blocks for wrong values, warns for a documented error |
| Transactions | rollback hides the rows from a second session; commit shows them; isolation level is restored | live: `TestTransactionEndSeenByAnotherSessionIntegration`, `TestBeginTxIsolationIntegration` | blocks |
| `CALL` and `EVALUATE` | the value is returned; with autocommit the work is committed, in a transaction a rollback undoes it | live | blocks |
| Server error in a transaction | the statement fails, earlier work can still be committed or rolled back | live: `TestServerErrorInTransactionIntegration` | blocks |
| CAS killed inside a transaction | the next call fails, nothing of the transaction is visible, the pool recovers | live: `TestConnectionLostInTransactionIntegration` ends the network connection. `TestLiveCASKilledInTransaction` kills the process and is run by hand | blocks |
| Broker restart while goroutines work | no wrong result; only errors from section 3 | `TestLiveBrokerRestart` is run by hand | blocks |
| `INSERT` sent, reply lost | the error says "outcome unknown"; a unique marker shows 0 or 1 rows, never 2 | live: `TestLostInsertIntegration` | blocks |
| Context ends while the server works | the context's error; the connection is not reused | live: `TestContextEndsWhileServerWorksIntegration`, `TestIntegrationRowsNextHonorsQueryContext`; fake server for the handshake and `CALL` | blocks |
| `COMMIT` reply lost | error, never success | live: `TestLostCommitIntegration` | blocks |
| TLS | a query over TLS; a wrong host name and an unknown CA are errors, and no password is sent in plain text | offline in CI; `TestLiveTLS` is run by hand | warns |
| Outside consumer | an empty module runs `go get` for the candidate, compiles and runs one query | in the release preflight | blocks |
| Other server versions | the live suite on 10.2, 11.0 and 11.2 | in the release preflight | blocks |
| Oldest supported Go | build and offline tests on the version in `go.mod` | in CI and in the release preflight | blocks |

### Making a failure visible first

For a new case, write the test against the current code and keep the failing output in the pull request:

- **Reply lost:** put a TCP proxy between the driver and the broker's CAS port, forward the request and drop the reply. Insert a unique value, then count it from a second connection.
- **CAS killed:** find the CAS process of the session, end it inside the disposable container, and run the next statement.
- **Values:** insert with a SQL literal and read through the driver, then bind through the driver and compare inside the server (`WHERE col = <literal>`). A round trip through the driver alone can hide two errors that cancel out.

### Comparison with JDBC

The official JDBC driver is a second opinion on meaning, not a model for Go types. Run the same SQL through both on the same server and compare these outcomes: number of rows, affected rows, `NULL` or not, the exact decimal text, the instant for zoned types, and which statements fail with which server code. Record differences that come from the language, such as `java.sql.Date` against `time.Time`, as expected. JDBC is not needed for a normal test run.

The release preflight ([`release-preflight.yml`](../.github/workflows/release-preflight.yml), [#63](https://github.com/cubrid-lab/cubrid-go/issues/63)) runs the tests that exist on the exact commit. It does not know this table: a green run says nothing about a case that is marked as missing, run by hand or tested with a fake server. This page does not change CI.

## 6. Open work that this page names

| Gap | Where |
|:----|:------|
| `NamedValueChecker`: which argument types the driver accepts itself | [#113](https://github.com/cubrid-lab/cubrid-go/issues/113) |
| Cases of the matrix in section 5 that are missing, run by hand or tested with a fake server only | [#72](https://github.com/cubrid-lab/cubrid-go/issues/72) |
| Decoding collections | needs an issue |
| `BLOB` and `CLOB` content | [#115](https://github.com/cubrid-lab/cubrid-go/issues/115) |
| Exported wire functions are not part of this contract | [#112](https://github.com/cubrid-lab/cubrid-go/issues/112) |
