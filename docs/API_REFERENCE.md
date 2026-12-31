# API Reference

Complete reference for the `cubrid-go` pure Go database driver.

## Table of Contents

- [Installation](#installation)
- [Driver Registration](#driver-registration)
- [DSN Format](#dsn-format)
- [database/sql Interface](#databasesql-interface)
  - [sql.Open](#sqlopen)
  - [sql.OpenDB with a Config](#sqlopendb-with-a-config)
  - [db.Query / db.QueryRow](#dbquery--dbqueryrow)
  - [db.Exec](#dbexec)
  - [db.Prepare](#dbprepare)
  - [db.Begin (Transactions)](#dbbegin-transactions)
  - [db.Ping](#dbping)
- [Connection Pool Configuration](#connection-pool-configuration)
- [Parameter Binding](#parameter-binding)
- [Type Mapping](#type-mapping)
  - [Go → CUBRID SQL Literals](#go--cubrid-sql-literals)
  - [CUBRID → Go Types](#cubrid--go-types)
- [Error Types](#error-types)
- [Server Version](#server-version)
- [Result Interface](#result-interface)
- [Protocol Details](#protocol-details)
  - [Exported Protocol Code](#exported-protocol-code)

---

## Installation

```bash
go get github.com/cubrid-lab/cubrid-go
```

**Requirements**: Go 1.21 or later.

---

## Driver Registration

The driver registers itself with `database/sql` automatically via `init()`. Import the package with a blank identifier to trigger registration:

```go
import (
    "database/sql"
    _ "github.com/cubrid-lab/cubrid-go"
)
```

The registered driver name is `"cubrid"`.

---

## DSN Format

```
cubrid://[user[:password]]@host[:port]/database[?autocommit=true&timeout=30s&readTimeout=0&tls=false]
```

### Parameters

| Parameter    | Type       | Default     | Description                                           |
|:-------------|:-----------|:------------|:------------------------------------------------------|
| `user`       | `string`   | `""`        | Database user (e.g., `dba`)                            |
| `password`   | `string`   | `""`        | Database password                                      |
| `host`       | `string`   | `localhost` | CUBRID broker hostname or IP address                   |
| `port`       | `int`      | `33000`     | CUBRID broker port                                     |
| `database`   | `string`   | *(required)* | Target database name                                  |
| `autocommit` | `bool`     | `true`      | Enable auto-commit mode. With `false`, use a `*sql.Tx` or a `*sql.Conn` for every change: see [`autocommit=false`](#autocommitfalse) |
| `timeout`    | `duration` | `30s`       | Connection timeout ([Go duration](https://pkg.go.dev/time#ParseDuration) format). Also bounds the session check before a request, the handshake when the connection reconnects and the isolation-level restore after a transaction; `0` disables the bound |
| `readTimeout` | `duration` | `0` (no bound) | How long to wait for the reply to a request that takes no context: each request for more rows (`FETCH`), `Commit` and `Rollback`. Like the read timeout of other Go database drivers it is off by default; set it above your slowest commit or rollback, because a reply that does not arrive in time retires the connection and leaves the outcome unknown |
| `tls` | `bool` | `false` | `true` requires TLS 1.2 or newer to a broker with `SSL=ON`. The certificate chain and the host name are verified, and the driver never falls back to a plain connection. See [TLS](TLS_TRANSPORT.md) |
| `tlsCA` | `string` | the system's roots | Path of a PEM file with the CA certificates to trust instead. Needs `tls=true`; read once, when the DSN is parsed |
| `tlsServerName` | `string` | `host` | Name or IP address that the certificate must be valid for. Needs `tls=true` |

### `autocommit=false`

A statement outside a `*sql.Tx` then leaves a transaction open, and nothing commits it for you:

- **`db.Exec` does not keep its work.** When the call ends, the connection goes back to the pool. The driver closes it instead, and the server rolls the work back. `Exec` returns no error. Otherwise the next caller of that connection would commit or roll back work that is not its own.
- **On one `*sql.Conn` the transaction stays open** until you end it. Get a `*sql.Tx` from `conn.BeginTx` and call `Commit`: it also commits the statements before it. `conn.Close` without that rolls back.
- **Each statement on `*sql.DB` opens a new connection**, a `SELECT` too. Read inside a `*sql.Tx` or on a `*sql.Conn` as well.

cubrid-go v0.3.0 and earlier gave the connection to the next caller with the transaction still open. A program with one caller at a time could rely on that: a `db.Exec`, or GORM's `AutoMigrate`, was committed by the next `Commit` on the same connection. In v0.3.0, `Commit` and `Rollback` also switched their connection to `autocommit=true` for good, so every later `db.Exec` on it was committed at once, also with several callers. **Such a program now loses that work.** Put it in a transaction, or use `autocommit=true`, the default.

### DSN Examples

```go
// Minimal — connects as anonymous user to localhost:33000
"cubrid://localhost/demodb"

// With user (no password)
"cubrid://dba@localhost:33000/demodb"

// With user and password
"cubrid://admin:secretpass@db.example.com:33000/production"

// Disable auto-commit (for manual transaction control)
"cubrid://dba@localhost:33000/demodb?autocommit=false"

// Custom timeout
"cubrid://dba@localhost:33000/demodb?timeout=10s"

// Several options combined
"cubrid://admin:pass@db.example.com:33000/mydb?autocommit=false&timeout=60s"

// TLS, with a private CA
"cubrid://admin:pass@db.example.com:33000/mydb?tls=true&tlsCA=/etc/ssl/cubrid-ca.pem"
```

### DSN Parsing Errors

| Condition | Error |
|:----------|:------|
| Invalid URL syntax | `cubrid: invalid DSN: cannot parse as a URL` |
| `@` after the host (in the database name, options or fragment) | `cubrid: invalid DSN: "@" after the host; percent-encode special characters in the password` |
| Wrong scheme (not `cubrid://`) | `cubrid: DSN scheme must be 'cubrid', got "..."` |
| Port number does not fit in an `int` | `cubrid: invalid port: value out of range` |
| Port number outside 1–65535 | `cubrid: invalid port: value out of range (must be between 1 and 65535)` |
| Invalid `autocommit` value | `cubrid: invalid autocommit: invalid syntax` |
| Invalid `timeout` value | `cubrid: invalid timeout: not a duration such as 30s` |
| Invalid `readTimeout` value | `cubrid: invalid readTimeout: not a duration such as 30s` |
| Negative `timeout` or `readTimeout` | `cubrid: invalid timeout: must not be negative` (or `readTimeout`); use `0` for no bound |
| Invalid `tls` value | `cubrid: invalid tls: invalid syntax (use true or false)` |
| Empty or repeated `tls`, `tlsCA` or `tlsServerName` | `cubrid: invalid tls: empty value` or `given more than once` |
| Any other option that starts with `tls`, in any case (`TLS`, `tlsca`) | `cubrid: unknown tls option in the DSN: ...` |
| `useSSL` and options that start with `ssl`, in any case, as the JDBC driver uses them | `cubrid: unknown TLS option in the DSN: ...` |
| `tlsCA` or `tlsServerName` without `tls=true` | `cubrid: tlsCA and tlsServerName need tls=true` |
| `tlsCA` file cannot be read or has no certificate | `cubrid: invalid tlsCA: cannot read the file: ...` or `the file has no PEM certificate` |
| Invalid percent escape or unescaped `;` in the query | `cubrid: invalid DSN: malformed options; ...` |
| Missing database name | `cubrid: database name is required in DSN` |

Other unknown options are ignored if the query is well formed. These errors do not include the password. Only the wrong-scheme error quotes
part of the DSN: the scheme, lowercased. When `cubrid://` is missing, that is
the text before the first `:`, usually the user name (`dba:secret@...` gives
`got "dba"`), never the password.

Percent-encode special characters in the user name and password (for example
`/` as `%2F`, `?` as `%3F`, `#` as `%23`, `%` as `%25`, space as `%20`).
Unescaped, `/`, `?` or `#` end the user information early: the user name and
the start of the password become the host and port, and the rest moves into
the database name, the options or the ignored URL fragment. Such a DSN is
rejected as an invalid URL, with the `"@" after the host` error, or, when
the start of the password is digits that are not a valid port, with the port error. For the
same reason, a database name cannot contain `@`, even percent-encoded as
`%40`, and an option value cannot contain an unescaped `@`.

Error chains: the invalid URL error does not wrap the `*url.Error` from
`net/url`, because that error and its reason can repeat parts of the DSN;
`errors.As` with a `*url.Error` target returns false. The port and
`autocommit` errors wrap `strconv.ErrRange` and `strconv.ErrSyntax` but no
longer a `*strconv.NumError`, which quotes the value. The `timeout` and `readTimeout` errors
wrap no error. The error for an unreadable `tlsCA` file wraps the cause without the
path, for example `fs.ErrNotExist`.

---

## database/sql Interface

cubrid-go implements the standard `database/sql/driver` interfaces:

| Interface | Implementation | Description |
|:----------|:---------------|:------------|
| `driver.Driver`, `driver.DriverContext` | `Driver` | Parses the DSN, creates a connector |
| `driver.Connector` | returned by `NewConnector` and `Driver.OpenConnector` | Creates connections from one configuration |
| `driver.Conn` | `conn` | TCP connection to CAS broker, with TLS if `tls=true` |
| `driver.Stmt` | `stmt` | Server-side prepared statement |
| `driver.Rows` | `rows` | Lazy result set with server-side cursor |
| `driver.Tx` | `tx` | Transaction (COMMIT / ROLLBACK) |
| `driver.Result` | `result` | LastInsertId + RowsAffected |
| `driver.Pinger` | `conn` | Connection health check |
| `driver.Validator` | `conn` | Keeps a connection retired by an interrupted request out of the pool |
| `driver.QueryerContext`, `driver.ExecerContext`, `driver.ConnBeginTx`, `driver.ConnPrepareContext` | `conn` | Context-aware query, exec, begin and prepare |
| `driver.StmtExecContext`, `driver.StmtQueryContext` | `stmt` | Context-aware execution of a prepared statement |

### sql.Open

Opens a connection pool to the CUBRID database.

```go
db, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
if err != nil {
    log.Fatal("failed to open database:", err)
}
defer db.Close()

// Verify the connection works
if err := db.Ping(); err != nil {
    log.Fatal("cannot reach CUBRID:", err)
}
```

> **Note**: `sql.Open` does NOT immediately connect. The first actual TCP connection happens on the first query or `Ping()`. It does parse the DSN, once for the whole pool, so an invalid DSN is an error of `sql.Open` itself.

The context of the call that needs a new connection (`PingContext`, `QueryContext`, `Conn` and so on) also bounds the dial and the handshake of that connection, together with the DSN `timeout`. If the context ends first, the call returns the context's error and the socket is closed. The exception is a call that waits because `SetMaxOpenConns` is reached: `database/sql` may open the next connection in the background with a context of its own. The waiting call still returns when its context ends, but that dial and handshake are then bounded by `timeout` alone, so keep `timeout` above `0`.

### sql.OpenDB with a Config

`NewConnector` takes the same settings as typed fields instead of a DSN, so a password or database name needs no percent-encoding:

```go
cfg := cubrid.NewConfig() // localhost:33000, autocommit on, timeout 30s, no read timeout
cfg.Host = "db.example.com"
cfg.Database = "production"
cfg.User = "app"
cfg.Password = os.Getenv("CUBRID_PASSWORD")

connector, err := cubrid.NewConnector(cfg)
if err != nil {
    log.Fatal(err)
}
db := sql.OpenDB(connector)
defer db.Close()
```

| Field | DSN part | Checked by `NewConnector` |
|:------|:---------|:--------------------------|
| `Host`, `Port` | host and port | host not empty, port 1 to 65535 |
| `Database` | path | not empty |
| `User`, `Password` | user information | |
| `AutoCommit` | `autocommit` | |
| `Timeout`, `ReadTimeout` | `timeout`, `readTimeout` | not negative; `0` means no bound |
| `TLS`, `TLSCA`, `TLSServerName` | `tls`, `tlsCA`, `tlsServerName` | the last two need `TLS`; the `TLSCA` file is read here and must have a certificate |

Start from `NewConfig()`. A `cubrid.Config{...}` literal has Go's zero values where a field is left out: autocommit off and no timeout. Printing a `Config` or a connector, logging it with `log/slog` and encoding a `Config` as JSON leave the password out (decoding JSON does not set it either). Two cases still show it: a `Config` in an unexported field of your own struct printed with `%v` or `%+v`, and other encoders such as gob and XML. `NewConnector` keeps a copy, so changing the `Config` afterwards does not change the pool.

### db.Query / db.QueryRow

Execute a SELECT and iterate over rows:

```go
// Query multiple rows
rows, err := db.Query("SELECT name, nation_code FROM athlete WHERE nation_code = ?", "KOR")
if err != nil {
    log.Fatal(err)
}
defer rows.Close()

for rows.Next() {
    var name, nation string
    if err := rows.Scan(&name, &nation); err != nil {
        log.Fatal(err)
    }
    fmt.Printf("%s (%s)\n", name, nation)
}
if err := rows.Err(); err != nil {
    log.Fatal(err)
}
```

> **Fetching more rows:** `rows.Next()` reads rows in blocks; when a block
> runs out it asks the server for the next one (`FETCH`). That request honors
> the context passed to `db.QueryContext` (canceling it, or reaching its
> deadline, ends iteration with the context's error) and, when the DSN sets
> `readTimeout`, is bounded by it. An interrupted `FETCH` retires the connection. See
> [Concurrency](CONCURRENCY.md).

Query a single row:

```go
var count int
err := db.QueryRow("SELECT COUNT(*) FROM athlete WHERE nation_code = ?", "KOR").Scan(&count)
if err != nil {
    log.Fatal(err)
}
fmt.Println("Athletes:", count)
```

#### Several statements in one query

When the SQL text holds several statements separated by semicolons (for
example `SELECT 1; SELECT 2`), the rows are those of the **first** statement.
The results of the later statements are not available: the driver does not
implement `driver.RowsNextResultSet`, so `rows.NextResultSet()` returns false.

With autocommit on, the driver commits the whole text as soon as it has
received the last row, or when you close the rows before that. CUBRID does this
itself only for a text with one statement. Always close the rows, or read them
to the end, and check `rows.Err()` and the error of `rows.Close()`: if the
`COMMIT` fails, `Query`, `rows.Err()` or `rows.Close()` returns an error that
says that the statements ran, and the connection is discarded.

- In a transaction, and with `autocommit=false`, the driver commits nothing.
- If other rows are open on the same `sql.Conn`, the text is committed when the
  last of them is closed, because a `COMMIT` would end them.
- Until then the work is not safe: it is undone if the connection is lost or if
  another statement on the same `sql.Conn` fails. If you start a transaction
  there, the work becomes a part of it.

This is about a query without arguments. With arguments, and in `Prepare`, the
driver refuses such a text; see
[Several statements with arguments](#several-statements-with-arguments).

### db.Exec

Execute INSERT, UPDATE, DELETE, or DDL statements:

```go
// INSERT
result, err := db.Exec(
    "INSERT INTO athlete (name, nation_code, gender, event) VALUES (?, ?, ?, ?)",
    "Hong Gildong", "KOR", "M", "Marathon",
)
if err != nil {
    log.Fatal(err)
}
id, _ := result.LastInsertId()
affected, _ := result.RowsAffected()
fmt.Printf("Inserted ID=%d, affected=%d\n", id, affected)

// UPDATE
result, err = db.Exec(
    "UPDATE athlete SET event = ? WHERE name = ?",
    "Sprint", "Hong Gildong",
)

// DELETE
result, err = db.Exec("DELETE FROM athlete WHERE nation_code = ?", "ZZZ")

// DDL
_, err = db.Exec(`
    CREATE TABLE IF NOT EXISTS products (
        id INTEGER AUTO_INCREMENT PRIMARY KEY,
        name VARCHAR(100) NOT NULL,
        price DOUBLE DEFAULT 0.0,
        created_at DATETIME DEFAULT SYSDATETIME
    )
`)
```

### db.Prepare

Create a reusable prepared statement for repeated execution:

```go
stmt, err := db.Prepare("INSERT INTO athlete (name, nation_code) VALUES (?, ?)")
if err != nil {
    log.Fatal(err)
}
defer stmt.Close()

athletes := []struct{ name, nation string }{
    {"Kim Yuna", "KOR"},
    {"Usain Bolt", "JAM"},
    {"Eliud Kipchoge", "KEN"},
}

for _, a := range athletes {
    _, err := stmt.Exec(a.name, a.nation)
    if err != nil {
        log.Printf("failed to insert %s: %v", a.name, err)
    }
}
```

> **Reconnects**: a prepared statement handle is valid only on the CAS session
> that prepared it. If the driver reconnected since then (for example after a
> broker restart), executing the statement without arguments returns
> `driver.ErrBadConn` before anything is sent, and `database/sql` prepares it
> again on another connection. A result set opened before the reconnect returns
> an `*OperationalError` from `rows.Next()` instead of fetching. See
> [Troubleshooting](TROUBLESHOOTING.md#prepared-statement-fails-after-a-broker-restart).

### db.Begin (Transactions)

Start a transaction — auto-commit is disabled until Commit or Rollback:

```go
tx, err := db.Begin()
if err != nil {
    log.Fatal(err)
}

_, err = tx.Exec("INSERT INTO orders (customer_id, total) VALUES (?, ?)", 42, 99.99)
if err != nil {
    tx.Rollback()
    log.Fatal(err)
}

_, err = tx.Exec("UPDATE inventory SET quantity = quantity - 1 WHERE product_id = ?", 7)
if err != nil {
    tx.Rollback()
    log.Fatal(err)
}

if err := tx.Commit(); err != nil {
    log.Fatal("commit failed:", err)
}
```

> **Behavior**: `Begin()` sets `autoCommit = false`. After `Commit()` or `Rollback()`, auto-commit is restored to the value configured in the DSN (`autocommit`, default `true`). If the CAS rejects the end-of-transaction request, the connection is discarded instead of returned to the pool, because its transaction state is unknown. `Commit()` and `Rollback()` take no context; the end-of-transaction request is bounded by the DSN `readTimeout` when it is set (the default is no bound). If its reply does not arrive in time, the call returns an `*OperationalError` saying the outcome is unknown (the transaction may or may not have committed; it is never reported as a success or as `driver.ErrBadConn`), and the connection is discarded.

> **`sql.TxOptions`**: `db.BeginTx` (and `sql.Conn.BeginTx`) honor `Isolation: sql.LevelReadCommitted` and `sql.LevelRepeatableRead`. The driver reads the session's isolation level, sets the requested one for the transaction (nothing is set if the session already has it) and puts the previous level back when the transaction ends. `nil` options, the zero value and `sql.LevelDefault` keep the session's level. These return an error before anything is sent: any other level (`cubrid: driver does not support isolation level Serializable`, and likewise for read uncommitted, write committed, snapshot and linearizable; CUBRID 11.x serializable behaves as repeatable read, so it is rejected rather than weakened) and `ReadOnly: true` (`cubrid: driver does not support read-only transactions`). With `autocommit=false`, a non-default level is also refused while statements run outside a transaction have left one open (`cubrid: cannot set the isolation level while the session has an open transaction; commit or roll back first`); commit or roll back first. If the CAS rejects the new level, `BeginTx` returns its error and no transaction starts. If putting the previous level back fails after `Commit` or `Rollback` (or gets no reply within the DSN `timeout`), the call still returns the transaction's own result, and the connection is discarded instead of returned to the pool. If the CAS session is replaced (reconnect) before the transaction's first statement, the requested level is set again on the new session; if that fails, the statement is not sent, it returns an error and the connection is discarded.

### db.Ping

Check that the connection to CUBRID is alive:

```go
if err := db.Ping(); err != nil {
    log.Fatal("CUBRID is unreachable:", err)
}
```

Ping sends a `GET_DB_VERSION` request (FC=15) to the server and expects a version string back, on a pooled connection as well as on a new one. `db.PingContext` honors its context: canceling it, or reaching its deadline, interrupts the request and returns the context's error. If the connection is dead and the driver cannot reconnect (for example, the broker is down), or the reply is malformed, Ping returns an error that matches `driver.ErrBadConn` (`errors.Is`) and names the cause; `database/sql` returns that error, without retrying the ping on another connection, and discards the connection instead of returning it to the pool. A connection whose ping (or query) was interrupted by its context is retired, and the driver's `driver.Validator` implementation makes `database/sql` close it rather than reuse it. Like any request, a ping on an idle connection first checks the CAS with `CHECK_CAS` and reconnects if the CAS dropped the session while the broker is still up.

---

## Connection Pool Configuration

cubrid-go uses Go's built-in `database/sql` connection pool. Configure it after `sql.Open`:

```go
db, err := sql.Open("cubrid", dsn)
if err != nil {
    log.Fatal(err)
}

// Maximum number of open connections (default: unlimited)
db.SetMaxOpenConns(25)

// Maximum idle connections kept in the pool (default: 2)
db.SetMaxIdleConns(5)

// Maximum lifetime for a connection (default: unlimited)
db.SetConnMaxLifetime(30 * time.Minute)

// Maximum idle time for a connection (default: unlimited)
db.SetConnMaxIdleTime(5 * time.Minute)
```

### Recommended Settings

| Workload | MaxOpen | MaxIdle | MaxLifetime | MaxIdleTime |
|:---------|:--------|:--------|:------------|:------------|
| Low traffic | 5 | 2 | 30m | 5m |
| Web server | 25 | 10 | 30m | 5m |
| High throughput | 50–100 | 25 | 15m | 3m |
| Background worker | 2–5 | 1 | 1h | 10m |

---

## Parameter Binding

cubrid-go uses `?` as the placeholder marker, consistent with MySQL-style drivers.

```go
// Positional parameters (the only supported style)
db.Query("SELECT * FROM t WHERE col1 = ? AND col2 = ?", val1, val2)
```

### How It Works

Arguments are always sent **bound**, next to the SQL, never inside it; the SQL
text is never rewritten.

- **Prepared statements** (`db.Prepare`, `tx.Prepare`, `conn.PrepareContext`):
  `Prepare` sends `PREPARE` (FC=2) once; every `Exec` and `Query` sends
  `EXECUTE` (FC=3) on that server handle with the arguments as typed values,
  so the statement is compiled once. While rows from the statement are still
  open, that handle is in use by the rows, so a further call prepares a
  separate temporary handle (`PREPARE` then `EXECUTE`) and releases it with
  its result; the statement is then compiled again for that call.
- **Direct queries with arguments** (`db.Query`, `db.Exec`, `tx.Exec` and the
  like, without `Prepare`): the SQL is prepared as a handle of its own,
  executed once with the bound values, and the handle is released (by `Exec`
  at once, by `Rows.Close` for a query). That is two round trips plus the
  release, where interpolation used one `PREPARE_AND_EXECUTE` (FC=41), which
  cannot carry bound values. To run the same SQL many times, prepare it.
- **Without arguments**, a direct query is sent as is with
  `PREPARE_AND_EXECUTE`.

Quotes, backslashes, NUL and Ctrl-Z bytes in a string need no escaping, and
the server's `no_backslash_escapes` setting does not change a bound value.

If a value cannot be bound, the call fails; the driver never falls back to
interpolating it into the SQL. A value without a verified encoding (below) is
rejected before anything is sent. A wrong argument count is rejected before
the statement runs: for a prepared statement before anything is sent, for a
direct call after `PREPARE` (whose handle is released) and before `EXECUTE`.
A value the server cannot convert to the column type is refused by the server
and nothing is stored.

> **Security Note**: Always pass user input as `?` arguments; never
> concatenate it into SQL. Bound values cannot change the SQL.

### Bound Value Types

| Go type | Sent as | Notes |
|:--------|:--------|:------|
| `nil` | `NULL` | |
| `bool` | `SMALLINT` 1 or 0 | CUBRID has no BOOLEAN |
| `int64` | `BIGINT` | Full range; the server rejects a value that does not fit the column |
| `float64` | `DOUBLE` | NaN and infinities are rejected before anything is sent (`*cubrid.ProgrammingError`) |
| `string` | `STRING` (UTF-8) | Stored as given, including quotes, backslashes and NUL bytes |
| `[]byte` | `BIT VARYING` | An empty or nil slice is sent as an empty `STRING`, which stores `X''` and equals `X''`: the protocol reads an empty binary value as NULL |
| `time.Time` | `DATETIME` | Converted to UTC, millisecond precision; a UTC year outside 1–9999 is rejected before anything is sent |

`database/sql` converts other values first (`int`, `float32`, `driver.Valuer`
and so on) to one of these. A value of any other type is an error before
anything is sent: the driver never formats it as text. For exact decimals,
pass a `string` such as `"12345678901234567890.0123456789"`; the server
converts it to the column's `NUMERIC` type and rejects a value that does not
fit. The server converts a bound value to the column type, and refuses what it
cannot convert (for example an `int64` beyond `INTEGER`, or a time before 1970
for `TIMESTAMP`) with an error instead of storing something else.

#### Comparing `CHAR` and `FLOAT` columns with arguments

In these two cases the server matches other rows than for the same value
written into the SQL, and reports no error. The official JDBC driver gets the
same results.

- **`CHAR(n)` with a list of arguments, on CUBRID 11.0 and later.** With two or
  more strings shorter than `n`, `c IN (?, ?)` matches no row and
  `c NOT IN (?, ?)` matches every row, so `DELETE ... WHERE c NOT IN (?, ?)`
  also deletes the rows to keep. Write `RTRIM(c) IN (?, ?)` or
  `c IN (CAST(? AS CHAR(5)), CAST(? AS CHAR(5)))`, or pad the strings with
  spaces to the length of the column. `c = ?` and `VARCHAR` columns are not
  affected.
- **`FLOAT` with a `float64`.** `f = ?` with `1.1` matches no row, because the
  argument is a `DOUBLE` and the stored `FLOAT` has fewer digits. Pass a
  `float32`, or write `f = CAST(? AS FLOAT)`.

The argument count must equal the number of `?` placeholders the server found
when preparing; otherwise the call fails and no `EXECUTE` is sent. A call
made while rows are still open prepares its temporary handle first and
checks the count afterwards, so a `PREPARE` may already have been sent. The
same holds for the next call after a failed re-prepare left the statement
without a handle. A direct driver call with no arguments while rows are open
sends `PREPARE_AND_EXECUTE` and does not run this count check.

### Prepared Statement Lifetime

- If the server reports that its plan for the handle is no longer valid
  (`CAS_ER_STMT_POOLING`: after the table was altered or recreated, or after
  the server refused to convert a bound value), the statement did not run;
  the driver releases the handle, prepares the SQL again and executes it once
  more. This retry applies to the statement's own reused handle. A call that
  runs on a temporary handle (while rows are open) is not retried: if the plan
  becomes invalid between its `PREPARE` and `EXECUTE`, the error is returned.
  Any other error is returned and never repeated.
- If the connection reconnected since `Prepare` (for example after a broker
  restart), the handle belongs to the old session and is never sent; a call
  that reuses the statement's own handle returns `driver.ErrBadConn` before
  sending anything. The exception is a call with arguments made while rows
  from the statement are still open: it prepares a temporary handle on the
  current session, so it can succeed after a reconnect. What happens after
  `driver.ErrBadConn` depends on how the statement was created. A statement
  from `db.Prepare` is prepared again by `database/sql` on another connection.
  A statement from `conn.PrepareContext` is pinned to its `sql.Conn`;
  `database/sql` closes that connection and does not prepare the statement
  elsewhere, so the caller must obtain a new connection and prepare the
  statement again.
- Running the statement again while rows from it are still open gives the new
  execution a handle of its own, so the open rows keep reading their own
  result.

### `InterpolateArgs` and `FormatValue`

The exported `InterpolateArgs` and `FormatValue` still format values as SQL
literals, for logs and debugging (the GORM dialector's `Explain` uses them).
They escape strings for the CUBRID default `no_backslash_escapes=yes` (single
quotes doubled), reject NaN, infinities and strings containing NUL or Ctrl-Z,
and are never used to execute SQL. Their output is not safe to execute
against a server with `no_backslash_escapes=no`.

---

## Type Mapping

### Go → CUBRID SQL Literals

Produced by `InterpolateArgs` and `FormatValue` for logging (the driver binds
arguments instead; see [Parameter Binding](#parameter-binding)):

| Go Type | CUBRID SQL | Notes |
|:--------|:-----------|:------|
| `nil` | `NULL` | |
| `bool` (true) | `1` | CUBRID has no native BOOLEAN |
| `bool` (false) | `0` | Mapped to SMALLINT |
| `int64` | `42` | |
| `float64` | `3.14` | |
| `string` | `'escaped'` | Single quotes doubled, backslashes escaped |
| `[]byte` | `X'cafe'` | Hex-encoded binary |
| `time.Time` | `DATETIME'2024-01-15 09:30:00.123'` | Millisecond precision |

### CALL and EVALUATE

`Query("CALL f(?)", x)` and `Query("EVALUATE expr")` return one row with one
column, the value. `Exec` runs the statement and drops the value. With
autocommit on, both return only after the work of the call is committed.
`OUT` parameters are not supported. A JSON value, as in
`EVALUATE JSON_OBJECT('a', 1)`, comes back as damaged bytes without an error,
because the server sends it without a type; read it with `SELECT` instead.

When a direct `Query` or `Exec` text holds more statements after the `CALL` or
`EVALUATE`, for example `EVALUATE 1; INSERT ...`, and autocommit is on, CUBRID
can commit all of them before it replies. `Exec` then succeeds. `Query` succeeds
too, but the value is lost: `rows.Next` returns false and `rows.Err()` (or the
`Scan` of `QueryRow`) returns an error that says that every statement ran. Do
not run the text again on that error. To read the value, send the statements
one by one.

A `ROLLBACK` in the text, also one to a savepoint, loses the value in the same
way, in an explicit transaction too. With autocommit on, the work that it did
not undo is committed.

### CUBRID → Go Types

When reading result rows, the driver returns these Go types:

| CUBRID Type | Go Type | Notes |
|:------------|:--------|:------|
| `SMALLINT`, `INTEGER`, `BIGINT` | `int64` | |
| `FLOAT`, `DOUBLE`, `MONETARY` | `float64` | |
| `NUMERIC` | `string` | Arbitrary precision preserved |
| `CHAR`, `VARCHAR`, `NCHAR`, `NVARCHAR`, `STRING` | `string` | |
| `DATE` | `time.Time` | Normalized to UTC |
| `TIME` | `time.Time` | Normalized to UTC |
| `TIMESTAMP`, `DATETIME` | `time.Time` | Normalized to UTC |
| zero date (`0000-00-00`) of any type above or with a time zone | not supported | Reading it returns an error that names the column, because `time.Time` has no such value. Select `CAST(column AS VARCHAR)`, or `NULLIF(column, DATE'0000-00-00')` to read it as `NULL`. The error ends the result set at that row: `database/sql` closes the rows, so the later rows are not read, even if the program does not use the date column. Change the query; the row cannot be skipped |
| `BIT`, `BIT VARYING` | `[]byte` | An empty value is an empty, non-nil `[]byte`, not `nil` |
| `BLOB`, `CLOB` | not supported yet | Reading a non-NULL value returns an error, because the cell holds the server's LOB locator and the driver does not read LOB data yet ([#115](https://github.com/cubrid-lab/cubrid-go/issues/115)). Select `BLOB_TO_BIT(column)` or `CLOB_TO_CHAR(column)` instead |
| `TIMESTAMPTZ`, `TIMESTAMPLTZ`, `DATETIMETZ`, `DATETIMELTZ` | `time.Time` | In the zone the server sends: a fixed offset (`+09:00`) or a named region (`Asia/Seoul`), **not** normalized to UTC. A named region needs a zone database (the system's, or `import _ "time/tzdata"`); without one, reading the value returns an error. For a named region the instant follows Go's zone database, which can differ from the server's. A wall-clock time that does not exist in the region according to that database, because clocks were set forward over it, is an error too |
| `SET`, `MULTISET`, `SEQUENCE` | not supported yet | `rows.Next` (and `Scan`) returns `cubrid: column "<name>": SET values are not supported yet` (or `MULTISET`, `SEQUENCE`); the connection stays usable. `ColumnTypeDatabaseTypeName` reports `SET`, `MULTISET` or `SEQUENCE`. A collection literal such as `{1,2,3}` is a `SEQUENCE`. The Go mapping for a later decoder is in the [driver contract](DRIVER_CONTRACT.md#collections) |
| `ENUM` | `string` | |
| `NULL` | `nil` | |

### Column Metadata

`rows.ColumnTypes()` returns one `*sql.ColumnType` per column:

| Method | Reports | `ok` is `false` for |
|:-------|:--------|:--------------------|
| `DatabaseTypeName()` | the CUBRID type name | |
| `ScanType()` | the Go type of the table above. `interface {}` for `BLOB`, `CLOB`, collections, a column without a type (`SELECT NULL`, `SELECT ?`) and `CALL` results | |
| `Length()` | the declared length: characters for `CHAR` and `VARCHAR`, bits for `BIT` and `BIT VARYING` | other types, and expressions whose length the server does not know |
| `DecimalSize()` | precision and scale of `NUMERIC` | other types |
| `Nullable()` | whether the column can be `NULL` | expressions, aggregates and derived columns, and a `NOT NULL` column in a statement with a join or `WITH ROLLUP` |

- `ScanType()` is the type of non-NULL values. To read a column that can be
  `NULL`, scan into a pointer or a `sql.Null*` type.
- The server sends the declaration of a table column, not the nullability of
  the result. An outer join or `WITH ROLLUP` can return `NULL` for a `NOT NULL`
  column, so the driver reports that column's nullability as unknown there.

---

## Error Types

An error that the server reports is a `*CubridError`, or one of three
subtypes that embed it. The driver picks the subtype from the reply's error
indicator and the error code, never from the message text, which the server
can localize.

### CubridError (Base)

The base error type. All CUBRID errors embed this struct, and `errors.As` with
a `*CubridError` target finds it in every subtype as well:

```go
type CubridError struct {
    Code      int    // CUBRID error code
    Message   string // Error message from the server
    Indicator int    // -1: the CAS reported the error; -2: the database server did; 0: the driver did
}
```

**Format**: `cubrid: [<code>] <message>`

```go
_, err := db.Exec("INSERT INTO t (id) VALUES (?)", 1)
var cubErr *cubrid.CubridError
if errors.As(err, &cubErr) && cubErr.Indicator == -2 && cubErr.Code == -670 {
    // unique or primary key violation
}
```

A CAS (broker) error code and a database server error code can have the same
number, so check `Indicator` before you compare `Code` with a database server
error code. `*CubridError` values that the driver produces itself have
`Indicator` 0 and code `-1`, except the `broker rejected connection` error,
which carries the broker's code. Some driver errors are not `*CubridError`
values at all, for example `driver.ErrBadConn`, DSN parsing errors and
network errors while connecting.

### IntegrityError

Raised for constraint violations: unique key, foreign key and NOT NULL.

```go
type IntegrityError struct{ CubridError }
```

```go
_, err := db.Exec("INSERT INTO t (unique_col) VALUES (?)", duplicateValue)
if err != nil {
    var intErr *cubrid.IntegrityError
    if errors.As(err, &intErr) {
        fmt.Printf("Constraint violation (code %d): %s\n", intErr.Code, intErr.Message)
    }
}
```

### ProgrammingError

Raised for SQL syntax and semantic errors and missing objects (tables,
columns, indexes, triggers, serials, stored procedures). The driver also
returns it for a value it cannot send, before the request.

```go
type ProgrammingError struct{ CubridError }
```

```go
_, err := db.Exec("SELEC * FORM invalid_table")
if err != nil {
    var progErr *cubrid.ProgrammingError
    if errors.As(err, &progErr) {
        fmt.Printf("SQL error (code %d): %s\n", progErr.Code, progErr.Message)
    }
}
```

### OperationalError

Raised for network failures, connection issues, or server-side operational problems.

```go
type OperationalError struct{ CubridError }
```

```go
_, err := db.Query("SELECT 1")
if err != nil {
    var opErr *cubrid.OperationalError
    if errors.As(err, &opErr) {
        fmt.Println("Connection problem:", opErr.Message)
    }
}
```

### Error Classification Logic

Only an error with the database server indicator (`Indicator == -2`) is
classified by its code. Codes are the CUBRID engine's (`src/base/error_code.h`):

| Code | CUBRID name | Raised for | Type |
|:-----|:------------|:-----------|:-----|
| -670 | `ER_BTREE_UNIQUE_FAILED` | duplicate primary key or unique value (INSERT, UPDATE, INSERT ... SELECT, adding a UNIQUE constraint over duplicates) | `IntegrityError` |
| -886 | `ER_UNIQUE_VIOLATION_WITHKEY` | unique constraint violation | `IntegrityError` |
| -922 | `ER_FK_INVALID` | foreign key value without a parent row | `IntegrityError` |
| -924 | `ER_FK_RESTRICT` | update or delete of a parent row that child rows reference | `IntegrityError` |
| -631 | `ER_NULL_CONSTRAINT_VIOLATION` | NULL (literal or bound) into a NOT NULL or primary key column | `IntegrityError` |
| -225 | `ER_OBJ_MISSING_NON_NULL_ASSIGN` | INSERT without a value for a NOT NULL column | `IntegrityError` |
| -1063 | `ER_SM_ATTR_NOT_NULL` | adding NOT NULL to a column that holds NULLs | `IntegrityError` |
| -493 | `ER_PT_SYNTAX` | syntax error; unknown table in a query | `ProgrammingError` |
| -494 | `ER_PT_SEMANTIC` | semantic error found when the statement is compiled: unknown column, object already exists, wrong value count, a constant expression that fails (`1/0`, a literal that does not fit the column) | `ProgrammingError` |
| -64 | `ER_LC_UNKNOWN_CLASSNAME` | unknown table (for example `RENAME TABLE`) | `ProgrammingError` |
| -273, -503, -773, -894 | `ER_SM_NO_INDEX`, `ER_TR_TRIGGER_NOT_FOUND`, `ER_QPROC_SERIAL_NOT_FOUND`, `ER_SP_NOT_EXIST` | missing index, trigger, serial, stored procedure | `ProgrammingError` |
| any other code, and every CAS error | | | `CubridError` |

The server reports some constraint problems as a semantic error (-494)
instead: for example `UPDATE t SET not_null_col = NULL` (literal or bound
NULL) is a `ProgrammingError`, not an `IntegrityError`. Dropping a primary key
that a foreign key references (-923) or truncating its table (-1284) is a
`CubridError`: the server refuses a schema change or a `TRUNCATE` because of
the foreign key definition, and no row was checked against a constraint, so
these are not reported as integrity errors.

The type used to depend on the message: the driver
looked for the words `unique`, `duplicate`, `foreign key` and `constraint
violation` (`IntegrityError`) and `syntax`, `unknown class`, `does not exist`
and `not found` (`ProgrammingError`). The codes above keep the type the
statements in the table had; NOT NULL violations (-631, -225, -1063) are now
`IntegrityError`, semantic errors (-494) are now always `ProgrammingError`,
-923 is no longer an `IntegrityError`, and an error whose code is not in the
table is a `CubridError` whatever its message says.

---

## Server Version

Retrieve the CUBRID server version string:

```go
// Using the underlying driver connection
db, err := sql.Open("cubrid", dsn)
if err != nil {
    log.Fatal(err)
}
conn, err := db.Conn(context.Background())
if err != nil {
    log.Fatal(err)
}
defer conn.Close()

// db.Ping sends GET_DB_VERSION but does not return the version string.
// To get the version string, use a raw SQL query:
var version string
err = db.QueryRow("SELECT VERSION()").Scan(&version)
if err != nil {
    log.Fatal(err)
}
fmt.Println("CUBRID version:", version)
```

---

## Result Interface

The `driver.Result` returned by `Exec()` provides:

### LastInsertId

Returns the first AUTO_INCREMENT value that the INSERT generated.

```go
result, err := db.Exec("INSERT INTO t (name) VALUES (?)", "test")
id, err := result.LastInsertId()
// id = the auto-generated primary key value
```

| Statement | `LastInsertId` |
|:--|:--|
| An `INSERT` or `REPLACE` that leaves the `AUTO_INCREMENT` column out, or gives it `NULL` or `DEFAULT` | The first generated value |
| No value was generated: no `AUTO_INCREMENT` column, an explicit id, no row inserted, or `ON DUPLICATE KEY UPDATE` updated the row | 0 |
| `ON DUPLICATE KEY UPDATE` with several rows that updated at least one of them | 0. The driver cannot tell which values were used |
| The column gets an expression, even one that is `NULL` | 0 |
| `INSERT ... SELECT` that gives the column a value from the query, or has `ON DUPLICATE KEY UPDATE` | An error. The driver cannot tell whether a value was generated |
| A text with several statements that starts with an `INSERT` | An error |
| `EXECUTE st USING ...` where `st` was prepared from an `INSERT` with the SQL statement `PREPARE` | An error. The text does not show the `INSERT` (`db.Prepare` is not affected) |
| A table of another server (`t@server`) | 0. The value is generated in a session that the driver does not see |
| The generated value does not fit in an `int64` (a `NUMERIC` column) | An error |
| The text has `\'` or `\"` in it, and the driver cannot tell whether the backslash is an escape (see below) | An error |
| Any other statement | 0 |

If a table has several `AUTO_INCREMENT` columns, the value is one that the server generated for one of them, not one that the statement gives: with two such columns, `INSERT INTO t (v, id) VALUES (1, 7)` returns the value of the other column.

An error from `LastInsertId` does not mean that the statement failed: `Exec` has returned it as successful. Do not run the `INSERT` again because of it.

**How it works.** The driver runs the `INSERT` as you wrote it, once, and commits, repeats or undoes nothing for it. After that it reads `LAST_INSERT_ID()` together with the names of the table's columns, in one query on the same CAS session. `LAST_INSERT_ID()` belongs to the session: after an `INSERT` that generated no value it is still the id of an earlier one. So the driver compares the statement with the columns of the table and returns the id only if this `INSERT` must have generated it. A trigger on the table changes nothing: `LAST_INSERT_ID()` is then still the value of the row that you inserted.

Which column is `AUTO_INCREMENT` is one more query, on the first `INSERT` into a table on each connection (two if the table has no such column). The driver keeps the answer for the connection. It reads it again when the names of the columns have changed, after a rollback, after a statement that failed, and after any statement on the connection other than `SELECT`, `INSERT`, `UPDATE` and `DELETE`, such as DDL or `CALL login(...)`. If the user may insert into the table but not read it, the driver asks after every `INSERT`, because another session can grant `SELECT` at any time.

- If the lookup fails, for example because the context ends during it, `Exec` still succeeds, because the `INSERT` has run, and `LastInsertId` returns the error.
- If the connection is lost before the lookup, `LastInsertId` returns an error too. A new session does not know the id.
- The lookup reads the definition of the table, so it can wait for a session that is just altering the table.

**Backslashes.** Where a string such as `'a\'` ends depends on the parameter `no_backslash_escapes` of the session. So if the text has a backslash directly before a quote, the driver asks the session with one more query, and keeps the answer until a statement runs that could change it. `LastInsertId` returns an error if the driver still cannot tell:

- The `INSERT` is a prepared statement. The server reads its text in `Prepare`, and the parameter may have changed since. After `SET SYSTEM PARAMETERS`, DDL, `CALL`, a rollback or a statement that failed on the same connection, the driver trusts the answer only if it already had the same one from an earlier `Exec` of this statement.
- The session has `no_backslash_escapes=no`, and the text has `\"` between double quotes. These can hold a name or a string, depending on the parameter `ansi_quotes`.

Pass such a string as an argument to avoid this.

**Limits.** In these cases the driver cannot tell, and `LastInsertId` can be the id of an earlier `INSERT` if this one generated none:

- The table is a view. The server does not say that a column of a view is `AUTO_INCREMENT`.
- The user may insert into the table but not read it (`SELECT`).
- Another session changes a column to or from `AUTO_INCREMENT` and keeps all column names (`ALTER TABLE ... MODIFY`, or a new table or view with the same columns). Connections that have already inserted into the table do not notice, and `LastInsertId` can also be 0 although a value was generated. Set `SetConnMaxLifetime` or restart the program after such a change.

### Several statements in one text

With autocommit on, `Exec` of a text such as `INSERT INTO t VALUES (1); SELECT 1` returns only after the work is committed. If the last statement is a `SELECT`, CUBRID keeps the transaction open for its result; the driver then sends `COMMIT`. If that fails, `Exec` returns an error that says that the statements ran, and the connection is discarded.

This `COMMIT` ends other rows that are still open on the same `sql.Conn`: reading more of them than the driver has already received fails with error -1012. An `Exec` of a single statement does the same with autocommit on. Read or close the rows first, or use a transaction.

All of this is about `Exec` without arguments.

### Several statements with arguments

`Exec`, `Query` and `QueryRow` with arguments, and `Prepare` with or without them, take a text with **one** statement. If the text holds more, they return a `*cubrid.ProgrammingError` before anything is sent to the server:

```go
_, err := db.Exec("INSERT INTO t VALUES (?); INSERT INTO t VALUES (2)", 1)
// cubrid: [-1] the text holds more than one statement, and nothing was executed: ...
```

CUBRID would run only the first statement there and report no error for the others. Run each statement in a call of its own, in a `*sql.Tx` if they belong together. In a transaction, the refusal changes nothing: the transaction stays open and usable.

cubrid-go v0.3.0 and earlier wrote the arguments into the text and ran all of it. When you upgrade a program that relies on that, split the text.

One statement may end with semicolons, and they may be followed by white space and comments. A semicolon in a string, a quoted name or a comment does not count.

The driver refuses a text only if it is sure. In these cases it cannot tell, or does not try to. It sends the text, and CUBRID does not run a second statement (except when a prepared statement without arguments runs again while its earlier rows are open; then the whole text runs):

- The text starts with `CREATE [OR REPLACE]` and `PROCEDURE`, `FUNCTION`, `TRIGGER` or `PACKAGE`, or with `BEGIN` or `DECLARE`. Such a statement can hold semicolons of its own.
- The text has a backslash directly before a quote, as in `'C:\'`, and a second statement is there only for one of the two ways to read the backslash. Which one the session uses depends on the parameter `no_backslash_escapes`, and for `\"` between double quotes also on `ansi_quotes`. Pass such a string as an argument.
- What follows the semicolon does not start with a letter from A to Z or a parenthesis.

### RowsAffected

Returns the number of rows affected by an INSERT, UPDATE, or DELETE statement.

```go
result, err := db.Exec("UPDATE products SET price = price * 1.1 WHERE category = ?", "electronics")
affected, err := result.RowsAffected()
fmt.Printf("%d products updated\n", affected)
```

---

## Protocol Details

### Connection Sequence

```mermaid
sequenceDiagram
    participant Client
    participant Broker as Broker (port 33000)
    participant CAS

    Client->>Broker: ClientInfoExchange (10 B)
    Broker-->>Client: CAS port (4 B)
    Client->>CAS: OpenDatabase (628 B)
    CAS-->>Client: Session info
    Client->>CAS: PrepareAndExecute (FC=41)
    CAS-->>Client: Result set + initial rows
    Client->>CAS: Fetch (FC=8)
    CAS-->>Client: More rows
```

### Wire Format

All messages use big-endian byte order. Framed responses follow this structure:

```
[DATA_LENGTH (4 bytes)][CAS_INFO (4 bytes)][body (DATA_LENGTH bytes)]
```

### Key Function Codes

| Code | Name | Purpose |
|:-----|:-----|:--------|
| 1 | `END_TRAN` | COMMIT or ROLLBACK |
| 2 | `PREPARE` | Prepare a SQL statement |
| 3 | `EXECUTE` | Execute a prepared statement, with bound values after its ten fixed arguments as (type, value) pairs |
| 6 | `CLOSE_REQ_HANDLE` | Release a server-side handle |
| 8 | `FETCH` | Fetch rows from a cursor |
| 15 | `GET_DB_VERSION` | Get server version (used for Ping) |
| 31 | `CON_CLOSE` | Close the connection |
| 41 | `PREPARE_AND_EXECUTE` | Prepare + execute in one round-trip; used only without arguments, as it cannot carry bound values |

### Exported Protocol Code

The package exports the code that builds and parses these messages, but not for
use in applications. **It is internal: do not use it.** Any 0.x release, a patch
release included, may change or remove it, because a protocol fix often has to
change it. The release notes name such changes.

| Public API | Internal, although exported |
|:-----------|:----------------------------|
| the driver name `cubrid` for `sql.Open`, and the DSN format | every `Write*` and `Parse*` function |
| `Driver`, `Config`, `NewConfig`, `NewConnector` | `PacketWriter`, `PacketReader` |
| `CubridError`, `IntegrityError`, `ProgrammingError`, `OperationalError` | `ColumnMetaData`, `ResultInfo` and the types that end in `Result` |
| `InterpolateArgs`, `FormatValue` | every constant (`Func*`, `Type*`, `Stmt*`, `Size*` and the others in `constants.go`) |

The public API follows the [release policy](RELEASE_POLICY.md#version-numbers). For
column types use `rows.ColumnTypes()` from `database/sql` instead of `ColumnMetaData`.
If your program needs one of the internal identifiers, please
[open an issue](https://github.com/cubrid-lab/cubrid-go/issues/new/choose) and say what for.
