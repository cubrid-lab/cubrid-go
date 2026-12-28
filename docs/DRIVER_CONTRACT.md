# Driver contract: interfaces, recovery, values and verification

**Status:** Proposed. Merging this page accepts it as the target for the 0.x line; it changes no code. Parent: [#60](https://github.com/cubrid-lab/cubrid-go/issues/60). It covers [#68](https://github.com/cubrid-lab/cubrid-go/issues/68) (interfaces and ownership), [#69](https://github.com/cubrid-lab/cubrid-go/issues/69) (recovery and retry), [#70](https://github.com/cubrid-lab/cubrid-go/issues/70) (values) and [#72](https://github.com/cubrid-lab/cubrid-go/issues/72) (verification).

"Exists" means the code is on `main`. "Live" means a test in this repository checks it against a real CUBRID server; CI runs those tests on CUBRID 11.4 only. A test that is only named as "missing" has not been written.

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
| `Driver` | exists | `Open` parses the DSN and opens one session | none |
| `DriverContext`, `Connector` | intended | parse the DSN once; honor the context of the dial and handshake | additive. `sql.Open` would start to report DSN errors at once instead of at the first use |
| `Conn`, `ConnPrepareContext` | exists | `PREPARE` on this session; cancel retires the session | none |
| `ConnBeginTx` | exists | default, read committed and repeatable read; every other option is an error before anything is sent | accepting more levels later is additive |
| `QueryerContext`, `ExecerContext` | exists | values are bound, never written into the SQL text | none |
| `Pinger` | exists | one `GET_DB_VERSION` round trip; `driver.ErrBadConn` when the session is unusable | none |
| `Validator` | exists | `false` once the session was retired | none |
| `SessionResetter` | intended | refuse a session that is still in a transaction; no round trip otherwise | additive. Needs proof that no caller relies on a transaction left open with `autocommit=false` |
| `StmtExecContext`, `StmtQueryContext` | exists | as for the connection | none |
| `NamedValueChecker` | needs proof | would allow types that `database/sql` rejects today, for example `uint64` above the BIGINT range as an exact error, or a decimal type | could change which Go types are accepted, so it needs its own issue |
| Named parameters (`sql.Named`) | unsupported | an error before anything is sent | none |
| `Rows`, `RowsColumnTypeDatabaseTypeName` | exists | names as the server sends them | none |
| `RowsColumnTypeLength`, `...Nullable`, `...PrecisionScale`, `...ScanType` | in review ([#174](https://github.com/cubrid-lab/cubrid-go/pull/174)) | unknown is reported as unknown, never guessed | additive |
| `RowsNextResultSet` | unsupported | a text with several statements returns the first result | adding it later is additive |
| `Result` | exists | `RowsAffected` is the server's count. `LastInsertId` reads `LAST_INSERT_ID()` on the same session after an `INSERT` | none |

`Connector` and `SessionResetter` are the only two worth adding on current evidence. Failure cases to write first:

| Interface | Fails today (red) | Must hold afterwards (green) |
|:----------|:------------------|:-----------------------------|
| `Connector` | `db.PingContext` with a canceled context still waits for the dial of a new connection, up to `timeout` | it returns the context's error at once, and no session stays open on the server |
| `Connector` | `sql.Open` accepts an invalid DSN | it returns the DSN error, without the password in the text |
| `SessionResetter` | a session with an open transaction (`autocommit=false`) returns to the pool, and the next caller continues that transaction | the next caller gets a session without an open transaction, and uncommitted work is not committed by it |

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
| Probe before a request fails, no open transaction | no | none: the driver reconnects and then sends | done by the driver, once | new generation | `TestCheckReconnectReconnectsWhenProbeFails` |
| The reconnect itself fails | no | the dial or handshake error | safe | retired | `TestCanceledReconnectHandshakeRetiresConn` |
| Socket dies before one byte of the request was accepted | no | `driver.ErrBadConn` | done by `database/sql` | retired | `TestRoundTripWriteFailureClassifiesByAcceptedBytes` |
| Write stops part way | unknown | `*OperationalError`, "execution outcome unknown" | **never automatic** | retired | same test |
| Reply lost after the request was sent, for example an `INSERT` | unknown | `*OperationalError`, "execution outcome unknown" | **never automatic** | retired | `TestRoundTripReadFailureAfterSentInsertMustNotBeRetried`, `TestDirectExecLostReplyIsNotReplayed` |
| Malformed reply | unknown | as above | **never automatic** | retired | `TestMalformedRepliesRetireConnection` |
| Context canceled or past its deadline while a reply is awaited | unknown | the context's error | **never automatic** | retired | `TestPreparedPathsRetireConnOnCancel`, `TestDirectPathsRetireConnOnCancel` |
| Context already over before the request | no | the context's error | safe | unchanged | `TestPreparedPathsAlreadyCanceledSendNothing` |
| Reply arrived, then the context ended | yes | none: the result is returned | not needed | unchanged | `TestReplyThatArrivedWinsOverLateCancel` |
| Server error in a complete reply | failed on the server | the server's error | the application decides | unchanged | `TestDirectExecServerErrorIsNotRetried` |
| `CAS_ER_STMT_POOLING` for a prepared handle | no | none: prepared again and run once more | done by the driver, once | unchanged | `TestPreparedExecReprepareOnStmtPooling`, live `TestIntegrationStmtPoolingErrorDoesNotConsumeSerial` |
| Prepared statement from an earlier generation | no | `driver.ErrBadConn`, or an explicit error while the connection has open rows | done by `database/sql` in the first case | unchanged | `TestStalePreparedStmtIsNotSentOnNewSession`, `TestStaleStatementDoesNotBlockPinnedConnWithOpenRows` |
| Rows from an earlier generation need another `FETCH` | the query ran before | `*OperationalError`; the rows already read stay valid | run the query again | unchanged | `TestStaleResultSetIsNotFetchedOnNewSession` |
| Connection lost inside a transaction | statements so far are rolled back by the server | the error of the request that noticed | the application repeats the whole transaction | retired | missing as a live test |
| Reply to `COMMIT` lost | unknown | `*OperationalError`, never success and never `ErrBadConn` | **never automatic**; check the data first | retired | `TestEndTranIsBoundedByTimeout` |
| `COMMIT` or `ROLLBACK` rejected | unknown | the server's error | **never automatic** | retired | `TestTxEndRejectedRetiresConn` |

Two rules follow from the table and must survive any refactoring:

1. `driver.ErrBadConn` means "not executed". Nothing that may have reached the CAS returns it. `Ping` is the one exception, because `GET_DB_VERSION` changes nothing.
2. An automatic second attempt happens only for the three "done by the driver" rows, and at most once.

Outside a transaction, a reconnect loses session state that the application set with SQL, such as user variables (`SET @v = ...`), system parameters and `LAST_INSERT_ID()`. The driver restores only what it set itself: autocommit and the isolation level of an open `BeginTx`. Code that relies on session state should use `sql.Conn` and handle its loss.

Earlier issues map as follows and stay closed: reconnect [#20](https://github.com/cubrid-lab/cubrid-go/issues/20), cancellation [#39](https://github.com/cubrid-lab/cubrid-go/issues/39), `ErrBadConn` [#41](https://github.com/cubrid-lab/cubrid-go/issues/41), stale handles [#43](https://github.com/cubrid-lab/cubrid-go/issues/43).

## 4. Values

Observed on CUBRID 11.4.7 with the driver on `main` (`c1c5353`), session time zone UTC. "Test" names the live test, if there is one.

### Reading

| CUBRID type | Go value | Rule | Test |
|:------------|:---------|:-----|:-----|
| `SMALLINT`, `INTEGER`, `BIGINT` | `int64` | exact over the whole range | `TestPreparedBindingIntegration` |
| `FLOAT`, `DOUBLE`, `MONETARY` | `float64` | `FLOAT` has 24 bits: 16777217 reads as 16777216, already rounded by the server | `TestRowCellSizesIntegration` |
| `NUMERIC` | `string` | exact, all 38 digits and trailing zeros; never `float64` | `TestDirectBindingIntegration` |
| `CHAR`, `NCHAR` | `string` | padded with spaces to the declared length, as stored | missing |
| `VARCHAR`, `NCHAR VARYING` | `string` | UTF-8 as sent; an empty string is not `NULL` | `TestPreparedBindingIntegration` |
| `BIT`, `BIT VARYING` | `[]byte` | left aligned: `B'101'` reads as `0xA0`. The bit length is not in the value | whole bytes only: `TestPreparedBindingIntegration` |
| `ENUM` | `string` | the label, not the index | missing |
| `JSON` | `string` | JSON text; the type name is `VARCHAR` | missing |
| `DATE` | `time.Time`, midnight UTC | a calendar date, not an instant | `TestRowCellSizesIntegration` |
| `TIME` | `time.Time` on 0000-01-01 UTC | only the clock fields have meaning | `TestRowCellSizesIntegration` |
| `DATETIME`, `TIMESTAMP` | `time.Time` in UTC | the fields that the server sends. For `TIMESTAMP` these are in the session time zone, so the instant is right only when that is UTC | `TestRowCellSizesIntegration` |
| `DATETIMETZ`, `DATETIMELTZ`, `TIMESTAMPTZ`, `TIMESTAMPLTZ` | `time.Time` with its zone | the instant and the offset or region | `TestIntegrationTimeZoneTypes` |
| `BLOB`, `CLOB` | error | never the locator. `BLOB_TO_BIT` and `CLOB_TO_CHAR` read the content | `TestIntegrationLOBScanFailsAndConversionWorks` |
| `SET`, `MULTISET`, `SEQUENCE` | error that names the column | never a guessed list. A later decoder must keep duplicates and order | `TestCollectionColumnsIntegration` |
| `NULL` | `nil` | never a zero value | `TestPreparedBindingIntegration` |

An error for one value affects that row only. The connection stays usable.

**Known gap.** CUBRID accepts the zero date. `DATE'0000-00-00'` and `DATETIME'0000-00-00 00:00:00'` read as 30 November of the year before year 0, with no error. Go's `time` package cannot represent that value, and the zero `time.Time` is a valid CUBRID date, so the rule above asks for an error that names the column.

### Collections

`SET`, `MULTISET` and `SEQUENCE` stay an error until a decoder exists. The proposed mapping for that decoder:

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

Two consequences of the UTC rule need care, and both are observed behavior:

- 28 February 01:02 in Seoul, bound to a `DATE` column, is stored as **27 February**. For a calendar date, pass a string such as `2026-02-28` or a `time.Time` built in UTC.
- A `DATETIMETZ` column receives the right instant only if the session time zone is UTC, and the original zone is not kept.

### Compatibility

These are the changes that would alter what `Scan` returns. Each needs its own issue, a `**Breaking:**` changelog entry and a minor release in 0.x:

- an error instead of a wrong date for the zero date
- content instead of an error for `BLOB`, `CLOB` and collections (additive for callers that handle the error)
- anything that changes the time zone rule for `time.Time`

## 5. Verification

A test counts as evidence for a server version only if it ran SQL on that version and asserted a result. CI already fails when no integration test passed or one was skipped.

**Environment to record with every result:** the driver commit or tag, `go version`, `SELECT version()`, the image digest and the time zone of the session.

### Matrix

"Blocks" means a release candidate cannot ship while the case fails or did not run.

| Area | Case and expected result | State | Release |
|:-----|:-------------------------|:------|:--------|
| Run guard | at least one integration test passed, none skipped | in CI | blocks |
| Statements | insert, update, delete, select with bound values; `RowsAffected` equals the rows changed | live | blocks |
| Prepared handles | reuse with other values; two open result sets; close while rows are open | live | blocks |
| Values | every row of section 4 as a round trip, with `NULL`, the smallest and the largest value | partly live | blocks for wrong values, warns for a documented error |
| Transactions | rollback hides the rows from a second session; commit shows them; isolation level is restored | live | blocks |
| Server error in a transaction | the statement fails, earlier work can still be committed or rolled back | missing | blocks |
| CAS killed inside a transaction | the next call fails, nothing of the transaction is visible, the pool recovers | missing | blocks |
| Broker restart while goroutines work | no wrong result; only errors from section 3 | fake server only | blocks |
| `INSERT` sent, reply lost | the error says "outcome unknown"; a unique marker shows 0 or 1 rows, never 2 | fake server only | blocks |
| Context ends while the server works | the context's error; the connection is not reused | live for `FETCH`, fake server for the rest | blocks |
| `COMMIT` reply lost | error, never success | fake server only | blocks |
| Outside consumer | an empty module runs `go get` for the candidate, compiles and runs one query | missing | blocks |
| Other server versions | the live suite on 10.2, 11.0 and 11.2 | missing | warns; the README names only versions that passed |
| Oldest supported Go | build and offline tests on the version in `go.mod` | see CI | blocks |

### Making a failure visible first

For a new case, write the test against the current code and keep the failing output in the pull request:

- **Reply lost:** put a TCP proxy between the driver and the broker's CAS port, forward the request and drop the reply. Insert a unique value, then count it from a second connection.
- **CAS killed:** find the CAS process of the session, end it inside the disposable container, and run the next statement.
- **Values:** insert with a SQL literal and read through the driver, then bind through the driver and compare inside the server (`WHERE col = <literal>`). A round trip through the driver alone can hide two errors that cancel out.

### Comparison with JDBC

The official JDBC driver is a second opinion on meaning, not a model for Go types. Run the same SQL through both on the same server and compare these outcomes: number of rows, affected rows, `NULL` or not, the exact decimal text, the instant for zoned types, and which statements fail with which server code. Record differences that come from the language, such as `java.sql.Date` against `time.Time`, as expected. JDBC is not needed for a normal test run.

The release gate that runs the "blocks" rows on the exact commit is [#63](https://github.com/cubrid-lab/cubrid-go/issues/63). This page does not change CI.

## 6. Open work that this page names

| Gap | Where |
|:----|:------|
| `Connector`: canceling `PingContext` or `QueryContext` does not stop the dial of a new connection. With `timeout=3s` and a server that does not answer, a 200 ms context returned after 3 s | needs an issue |
| `SessionResetter`: with `autocommit=false`, an uncommitted `INSERT` was visible to the next user of the pool and was committed by that user's `Commit` | needs an issue |
| Zero dates read as a wrong date | [#177](https://github.com/cubrid-lab/cubrid-go/pull/177) |
| `LastInsertId` for tables without `AUTO_INCREMENT` | [#111](https://github.com/cubrid-lab/cubrid-go/issues/111) |
| Decoding collections | needs an issue |
| `BLOB` and `CLOB` content | [#115](https://github.com/cubrid-lab/cubrid-go/issues/115) |
| Exported wire functions are not part of this contract | [#112](https://github.com/cubrid-lab/cubrid-go/issues/112) |
