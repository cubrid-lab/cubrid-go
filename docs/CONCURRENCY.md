# Concurrency and reconnects

This document states what cubrid-go guarantees when it is used from several
goroutines, and how that interacts with the driver's automatic reconnect. It
records the result of the audit in
[#20](https://github.com/cubrid-lab/cubrid-go/issues/20) and the tests that
check it.

## Summary

- **Use the driver through `database/sql`.** `*sql.DB` is safe for concurrent
  use by many goroutines. So are `*sql.Stmt`, and the methods of `*sql.Tx` and
  `*sql.Conn`, as the `database/sql` documentation describes. `*sql.Rows` is
  for one goroutine at a time, except that `database/sql` itself may close it
  from another goroutine when its context is canceled.
- **One physical connection serves one request at a time.** Each pooled
  connection is one CAS session on one TCP socket. The CAS protocol has one
  outstanding request per session and replies carry no request identifier, so
  a second request must not be sent before the reply to the first has been
  read. Concurrency comes from the pool: concurrent goroutines use different
  connections. Size it with `SetMaxOpenConns` (see
  [Connection Pooling](../README.md#connection-pooling)).
- **This limit comes from the CAS protocol and the driver's session state,
  not from Go's `net.Conn`.** `net.Conn` allows concurrent method calls; for
  example the driver's cancel watcher calls `SetDeadline` while another
  goroutine is blocked in `Read`. What must not happen concurrently is two CAS
  request/reply exchanges, or an exchange and a reconnect, on one session.
- **A reconnect only happens inside a request, on that request's
  connection.** It never affects another pooled connection, and it cannot run
  while another request on the same connection is in flight.
- **Handles never cross sessions.** Prepared statements and result sets
  remember which physical session created them. After a reconnect they are
  refused before anything is sent (see
  [Troubleshooting](TROUBLESHOOTING.md#prepared-statement-fails-after-a-broker-restart)).
- **Direct use of the driver types is single-goroutine.** If you use the
  `driver.Conn`, `driver.Stmt`, `driver.Rows` or `driver.Tx` values directly
  (for example through `(*sql.Conn).Raw`), use each connection and everything
  created from it from one goroutine at a time, as the `database/sql/driver`
  contract requires. The driver still serializes requests on one connection
  with its own mutex, but that is a safety net, not a supported way to share a
  connection.

## How `database/sql` calls the driver

Verified against the `database/sql` source of Go 1.21.0, 1.22.0 and 1.23.4,
where the relevant functions are identical. CI runs the tests below on Go 1.21
and 1.22.

`database/sql` keeps one mutex per physical connection (its `driverConn`) and
holds it for every call into the driver for that connection:

| `database/sql` operation | Driver call | Lock held by `database/sql` |
|:--|:--|:--|
| `Query`, `Exec`, `Begin`, `Prepare` (on `DB`, `Conn` or `Tx`) | `conn.QueryContext`, `ExecContext`, `BeginTx`, `PrepareContext` | connection lock |
| `Stmt.Query`, `Stmt.Exec` | `stmt.QueryContext`, `stmt.ExecContext` | statement lock, which is the connection lock |
| `Rows.Next` | `rows.Next` | connection lock |
| `Rows.Close`, including the close `database/sql` runs on its own goroutine when the query's context is canceled | `rows.Close` | connection lock, after any running `Rows.Next` returns |
| `Stmt.Close` of a statement prepared on a `Tx` or `Conn` | `stmt.Close` | statement lock, which is the connection lock |
| `Stmt.Close` of a `DB` statement | `stmt.Close` | statement lock, which is the connection lock; while a request uses the connection, the close is deferred until the connection is returned to the pool |
| `Tx.Commit`, `Tx.Rollback`, including the rollback when the transaction's context is canceled | `tx.Commit`, `tx.Rollback` | connection lock |
| giving a connection back to the pool, taking one from it | `conn.IsValid`, `conn.ResetSession` | connection lock |
| closing a pooled connection | `conn.Close` | connection lock |

So `database/sql` never calls into one driver connection from two goroutines
at once. The only goroutine that runs alongside a driver call on the same
connection is the driver's own cancel watcher, described next.

## Inside the driver

### The connection mutex

`conn.mu` is held for the whole of every request: from building the request,
through the out-of-transaction `CHECK_CAS` probe and any reconnect, to reading
the reply. Every path that can send a request or reconnect holds it:

| Entry point | Can reconnect | Holds `conn.mu` | Cancel watcher |
|:--|:--|:--|:--|
| `conn.QueryContext`, `conn.ExecContext` (including the `PREPARE` and `EXECUTE` of a call with arguments, the `LAST_INSERT_ID()` lookup and handle cleanup inside them) | yes | yes | yes |
| `conn.Ping` | yes | yes | yes |
| `conn.PrepareContext`, `stmt.ExecContext`, `stmt.QueryContext` (including preparing a statement again, the `LAST_INSERT_ID()` lookup and handle cleanup inside them) | yes | yes | yes |
| `conn.Prepare`, `stmt.Exec`, `stmt.Query` (context-free forms, which `database/sql` does not call), `conn.ServerVersion`, `stmt.Close` | yes | yes | no |
| `rows.Next` (when it fetches more rows) | yes | yes | yes (the query's context, and the DSN `readTimeout` when set) |
| `rows.Close` (when the rows own their handle), and `rows.Next` or `rows.Close` when it sends a closed statement's deferred `CLOSE_REQ` | yes | yes | no |
| `tx.Commit`, `tx.Rollback` | yes | yes | no (`END_TRAN` is bounded by the DSN `readTimeout` when set) |
| `conn.Begin`, `conn.BeginTx` | no (nothing is sent) | yes (`BeginTx` rejects unsupported options before it takes the lock) | no |
| `conn.IsValid` (`driver.Validator`), `conn.ResetSession` (`driver.SessionResetter`); they read `closed`, `autoCommit` and `casInfo`, so that `database/sql` drops a retired connection, or one with an open transaction and autocommit off, instead of handing it to the next caller | no (nothing is sent) | yes | no |
| `conn.Close` | no | yes | no |

### Connection state and what protects it

| State | Written by | Protection |
|:--|:--|:--|
| `socket` | `connect` (handshake and reconnect), `checkReconnect` | `conn.mu` and `sockMu`, through `setSocket`; or before `connector.Connect` returns the connection. The cancel watcher reads it under `sockMu` only. |
| `generation` (physical session number) | `connect` | `conn.mu` |
| `casInfo` (CAS status, including in/out of transaction) | `connect`, every reply, `CHECK_CAS` | `conn.mu` |
| `closed` | `Close`, `retireTransport`, an interrupted probe | `conn.mu`, or before `connector.Connect` returns the connection (`retireTransport` on a failed handshake) |
| `autoCommit` | `Begin`, `BeginTx`, `Commit`, `Rollback` | `conn.mu` |
| `protoVer` | `connect` | `conn.mu` |
| `reqCtx`, `reqDeadline` (running request) | start and end of `QueryContext`, `ExecContext`, `PrepareContext`, `stmt.ExecContext`, `stmt.QueryContext`, `BeginTx`, `Ping`; `connector.Connect` for the dial and handshake | `conn.mu`, or before `connector.Connect` returns the connection |
| `canceled` (sticky cancellation of the running request) | cancel watcher; cleared when the watcher stops | atomic |
| host, port, credentials, `timeout`, `readTimeout`, TLS settings | `connector.Connect` | not changed after `Connect` |
| `stmt.closed`, `stmt.queryHandle`, `stmt.openRows` (rows that may still fetch with the statement's handle); `stmt.generation`, `stmt.stmtType`, `stmt.bindCount`, `stmt.columns` | `stmt.Close`, `stmt.Query`, `stmt.Exec` (which prepare the statement again when the server no longer has a valid plan for it), and `rows.Next`/`rows.Close` when they stop using the handle | `conn.mu` |
| statement SQL (`query`) | `conn.Prepare` | not changed after `Prepare` |
| `rows` buffer, offsets, `closed`, `queryHandle`, `stmt` | `rows.Next`, `rows.Close` | the caller (`database/sql` connection lock) |

### The cancel watcher

`QueryContext`, `ExecContext`, `Ping`, `PrepareContext` and the statement's
`ExecContext` and `QueryContext` start a goroutine that waits for the
request's context. When the context is done it sets `canceled`, reads the
current socket under `sockMu` and expires its deadline, which makes the
blocked `Read` or `Write` return. A reconnect may replace the socket, or leave
none while it dials; `setSocket` gives a new socket an expired deadline if the
request was already canceled, and every later deadline the request sets keeps
the socket expired. The watcher is stopped and waited for before the request
releases `conn.mu`, so it never touches the next request on the connection.

`connector.Connect` starts the same watcher for the dial and handshake of a new
connection. Nothing else can use that connection yet, so it does not take
`conn.mu`.

### Reconnects and requests in flight

A reconnect runs only from `checkReconnect`, at the start of a request, with
`conn.mu` held. Because every request path holds `conn.mu`, no other request
on that connection can be in flight, and the replaced socket is never used by
another goroutine. A reconnect that fails retires the connection, and a
request whose reply was lost is never retried (see
[Troubleshooting](TROUBLESHOOTING.md#an-insert-failed-after-send-and-its-outcome-is-unknown)). Other pooled connections have their
own socket and state and are not affected.

### Closing a statement while its rows are open

`database/sql` closes a statement prepared on a `*sql.DB` only after its
open `Rows` are closed, but it closes a statement prepared on a `Tx` or a
`*sql.Conn` at once, even while `Rows` from it are open. Those rows fetch
with the statement's server handle, and CUBRID gives a released handle
number to the next `PREPARE` on the session: on CUBRID 11.0 and 11.2, rows
whose handle was released and reused went on to return the other
statement's rows, with no error ([#86](https://github.com/cubrid-lab/cubrid-go/issues/86)). The driver
therefore counts, under `conn.mu`, the rows that may still fetch with a
statement's handle. While there are any, `stmt.Close` only marks the
statement closed, and the last of those rows to be closed, or to read its
last row, sends the `CLOSE_REQ`. When it is the final `rows.Next` that sends
it, that `Next` makes one extra round trip, under `conn.mu` like any other
request. The rows keep working after the statement is closed, as they do
for a `*sql.DB` statement. If the connection has reconnected in the
meantime, the deferred close sends nothing, like any other handle from an
earlier session.

Executing the statement again while such rows are open has the same root:
`EXECUTE` on the prepared handle makes the CAS replace the cursor those rows
fetch from, and on CUBRID 11.2 they went on to read the new result from
their own offset, with no error. While rows from a statement can still
fetch, `stmt.Query` and `stmt.Exec` therefore give the new execution a
handle of its own: without arguments they run the statement's SQL with
`PREPARE_AND_EXECUTE`; with arguments they prepare it again and run that
handle with the values bound, because `PREPARE_AND_EXECUTE` cannot carry
bound values. Each result set reads its own rows.

## Known limitations

These are not data races, but they affect what a concurrent application can
expect:

- Querying, executing, pinging, preparing a statement and running a
  prepared statement watch their context: canceling it, or reaching its
  deadline, while the reply is outstanding returns the context's error and
  retires the connection, which `database/sql` then closes instead of
  reusing. A reply that has already arrived wins over a later cancellation:
  the call returns its result, and if the cancellation interrupts the
  cleanup that follows (releasing the handle a direct query or execution
  opened for itself, the
  `LAST_INSERT_ID()` lookup), the connection is retired so the handle is not
  left on a pooled session, and a failed lookup is reported by
  `Result.LastInsertId` rather than by `Exec`. One case differs: `Exec` of a
  text with several statements, with autocommit on, can need a `COMMIT` of its
  own (see [Several statements in one text](API_REFERENCE.md#several-statements-in-one-text)).
  A cancellation before the reply to that `COMMIT` makes `Exec` return an error
  that says that the statements ran and matches the context's error
  (`errors.Is`).
- Fetching more rows (`Rows.Next` when its buffered rows run out) honors the
  context the query ran with, which `database/sql` keeps watching for the
  life of the rows: if the context has already ended, no `FETCH` is sent and
  `Next` returns the context's error; if it ends while the `FETCH` reply is
  outstanding, `Next` returns the context's error and the connection is
  retired. When the DSN sets `readTimeout` (off by default), each `FETCH` is also
  bounded by it: without a reply in time, `Next` returns an error that names
  the timeout and the connection is retired. With `readTimeout` set, rows from
  a query without a deadline cannot hold their connection forever; without
  it, only the query's context ends a `FETCH` that gets no reply. A `FETCH`
  from `tx.Query` (which uses `context.Background()`) does not stop when the
  transaction's own context ends; pass that context to `tx.QueryContext` if
  you want it to.
- `Commit` and `Rollback` take no context, and `database/sql` also calls
  `Rollback` on its own goroutine when the transaction's context ends. Their
  `END_TRAN` request is bounded by the DSN `readTimeout` when it is set. If the reply does not
  arrive in time (or arrives cut short), whether the transaction committed
  is unknown: the call returns an `*OperationalError` that says the outcome
  is unknown, never success and never `driver.ErrBadConn`, and the
  connection is retired. Check the data before you retry a transaction
  after such an error. Without `readTimeout` (the default), `FETCH` (without a context
  deadline) and `END_TRAN` are unbounded; set it above the slowest commit
  or rollback you expect. The `COMMIT` that the driver sends itself after a
  query with several statements (see
  [Several statements in one query](API_REFERENCE.md#several-statements-in-one-query))
  has the same bound. Closing rows that own their handle
  (`CLOSE_REQ`) is not bounded yet.
- A statement closed while rows from it are open keeps its server handle,
  one of the CAS's limited query entries, until those rows are closed or
  have read their last row. `database/sql` closes its `Rows` when they are
  drained, the `Tx` ends or the context is canceled; rows that are never
  closed hold the connection, and with it the handle.

## Tests

Run with `go test -race`:

- `TestTxStmtCloseDoesNotInterleaveWithRowsFetch`: a statement prepared on a
  `Tx` is closed from another goroutine while `Rows.Next` waits for a FETCH
  reply on the same connection; the CAS must receive nothing until that reply
  has been read.
- `TestTxStmtCloseReleasesHandleOfOpenRows` and the tests in
  `stmt_close_test.go`: closing a statement while its rows are open defers
  the `CLOSE_REQ` until the last of them is done, the CAS never receives a
  `FETCH` after it, a deferred close of a handle from an earlier session
  sends nothing, and executing the statement again while its rows are open
  uses a new handle (#86). `TestTxStmtCloseWithOpenRowsIntegration` and
  `TestStmtReexecuteWithOpenRowsIntegration` check both on a live server.
- `TestRowsClosedByCancelWhileNextReconnects`: `database/sql` closes rows on
  context cancellation while `Next` reconnects; no later session receives the
  old handle.
- `TestConcurrentDBUseAcrossBrokerRestarts`: queries, prepared statements,
  fetches and transactions from eight goroutines while the broker restarts;
  no session receives a handle it did not issue.
- `TestRowsFetchHoldsConnMutex`, `TestRowsCloseHoldsConnMutex`: direct driver
  use; FETCH and CLOSE_REQ hold the connection mutex until their reply has
  been read.
- `TestPingContextCanceled`, `TestDBPingContextDiscardsDeadConn` and the
  other tests in `ping_test.go`: `db.PingContext` sends `GET_DB_VERSION` on a
  pooled connection, returns promptly when its context is canceled or its
  deadline passes, and a dead connection returns `driver.ErrBadConn` and is
  discarded from the pool; a connection retired by a canceled ping or query
  is not reused (`driver.Validator`) (#88).
- `TestPreparedPathsHonorContextCancellation`,
  `TestPreparedPathsRetireConnOnCancel` and
  `TestPreparedPathsAlreadyCanceledSendNothing` in `context_test.go`:
  `PrepareContext`, `Stmt.ExecContext` and `Stmt.QueryContext` return
  `context.Canceled` within a second when the CAS holds the reply, the
  interrupted connection is retired (`IsValid` is false, the next request
  returns `driver.ErrBadConn` without sending) and not reused by the pool,
  and an already canceled context sends nothing (#87).
  `TestReplyThatArrivedWinsOverLateCancel` and `TestLastInsertIDLookupCanceled`:
  a cancellation after the reply arrived returns the result without leaving
  the handle on a pooled session, and one during the `LAST_INSERT_ID()` lookup
  keeps `Exec` successful with `LastInsertId` returning the error.
- `TestCancelWatcherSkipsSocketClearedByReconnect`,
  `TestLateCancelDoesNotLeakIntoNextRequest`, `TestCancelDuringReconnectDial`
  and the stale-handle tests in `stale_handle_test.go` cover the cancel
  watcher and handle ownership across reconnects.
