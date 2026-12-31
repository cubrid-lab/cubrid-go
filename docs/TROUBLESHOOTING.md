# Troubleshooting

Common issues and solutions when using cubrid-go.

## Table of Contents

- [Connection Issues](#connection-issues)
  - [Cannot connect to CUBRID broker](#cannot-connect-to-cubrid-broker)
  - [Broker rejected connection](#broker-rejected-connection)
  - [Connection timeout](#connection-timeout)
  - [dial CAS error after broker handshake](#dial-cas-error-after-broker-handshake)
  - [Database name is required](#database-name-is-required)
  - [`malformed CAS reply` error](#malformed-cas-reply-error)
  - [Prepared statement fails after a broker restart](#prepared-statement-fails-after-a-broker-restart)
- [Query Issues](#query-issues)
  - [Expected N bind args, got M](#expected-n-bind-args-got-m)
  - [The text holds more than one statement](#the-text-holds-more-than-one-statement)
  - [Unsupported value type](#unsupported-value-type)
  - [LastInsertId returns 0](#lastinsertid-returns-0)
  - [Numeric precision loss](#numeric-precision-loss)
- [Date/time values are returned as time.Time (UTC)](#datetime-values-are-returned-as-timetime-utc)
- [Transaction Issues](#transaction-issues)
  - [A migration failed midway](#a-migration-failed-midway)
  - [Connection left in non-autocommit mode](#connection-left-in-non-autocommit-mode)
  - [A change is gone with autocommit=false](#a-change-is-gone-with-autocommitfalse)
- [GORM Issues](#gorm-issues)
  - [unsupported ON CONFLICT](#unsupported-on-conflict)
  - [Existing row, whose primary key is not known](#existing-row-whose-primary-key-is-not-known)
  - [Limit or Order on Update and Delete](#limit-or-order-on-update-and-delete)
  - [transaction has already been committed or rolled back, after a nested transaction](#transaction-has-already-been-committed-or-rolled-back-after-a-nested-transaction)
  - [BOOLEAN field stored as SMALLINT](#boolean-field-stored-as-smallint)
  - [AutoMigrate fails on existing table](#automigrate-fails-on-existing-table)
  - [AutoMigrate warns that a column is not what the model says](#automigrate-warns-that-a-column-is-not-what-the-model-says)
  - [AutoMigrate cannot create a foreign key (error -921)](#automigrate-cannot-create-a-foreign-key-error--921)
  - [AUTOINCREMENT vs AUTO_INCREMENT](#autoincrement-vs-auto_increment)
  - [Empty DEFAULT clause in DDL](#empty-default-clause-in-ddl)
- [Type Issues](#type-issues)
  - [BLOB/CLOB handling](#blobclob-handling)
  - [SET/MULTISET/SEQUENCE columns](#setmultisetsequence-columns)
  - [MONETARY type](#monetary-type)
  - [No native BOOLEAN](#no-native-boolean)
- [Performance Issues](#performance-issues)
  - [Slow queries with large result sets](#slow-queries-with-large-result-sets)
  - [Connection pool exhaustion](#connection-pool-exhaustion)
  - [High memory usage on large fetches](#high-memory-usage-on-large-fetches)
- [Security Considerations](#security-considerations)
  - [Parameter binding](#parameter-binding)
  - [SQL injection prevention](#sql-injection-prevention)
- [Docker / Development Environment](#docker--development-environment)
  - [Setting up a test CUBRID instance](#setting-up-a-test-cubrid-instance)
  - [Container won't start](#container-wont-start)

---

## Connection Issues

### Cannot connect to CUBRID broker

**Error**: `cubrid: [-1] dial broker localhost:33000: connect: connection refused`

**Causes and solutions**:

1. **CUBRID is not running**
   ```bash
   # Check if CUBRID broker is listening
   netstat -tlnp | grep 33000

   # Start CUBRID (Docker)
   docker compose up -d
   docker compose logs cubrid
   ```

2. **Wrong host or port**
   ```go
   // Verify the DSN
   db, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
   //                                       ^^^^^^^^^ ^^^^^
   //                                       host      port
   ```

3. **Firewall blocking port 33000**
   ```bash
   # Allow broker port
   sudo ufw allow 33000/tcp
   ```

### Broker rejected connection

**Error**: `cubrid: [-N] broker rejected connection`

**Causes**:

- CUBRID broker has reached its maximum connection limit
- The database name doesn't exist on the server
- Broker is in maintenance mode
- `[-1103]`: the DSN and the broker do not agree on TLS. The rest of the error says which side to change; see [TLS](TLS_TRANSPORT.md#errors)

**Solutions**:

```bash
# Check broker status
cubrid broker status

# Increase max connections in cubrid_broker.conf
# MAX_NUM_APPL_SERVER=50

# Verify the database exists
cubrid server status
```

### Connection timeout

**Error**: Hangs or returns timeout error after 30 seconds.

**Solutions**:

```go
// Increase the timeout in the DSN
dsn := "cubrid://dba:@remote-host:33000/demodb?timeout=60s"

// Or for very slow networks
dsn := "cubrid://dba:@remote-host:33000/demodb?timeout=120s"
```

### dial CAS error after broker handshake

**Error**: `cubrid: [-1] dial CAS <host>:<port>: connect: connection refused`

This means the broker handshake succeeded, but the driver cannot connect to the redirected CAS port.

**Common cause**: The CAS port is on a different interface or blocked by a firewall.

**Solution**: Ensure all CAS ports (configured in `cubrid_broker.conf`) are accessible from the client.

### Database name is required

**Error**: `cubrid: database name is required in DSN`

The DSN must include a database path:

```go
// WRONG
sql.Open("cubrid", "cubrid://dba@localhost:33000")

// CORRECT
sql.Open("cubrid", "cubrid://dba@localhost:33000/demodb")
```

---

### An INSERT failed after send and its outcome is unknown

When a request has reached the CUBRID CAS but its reply is lost (network
reset, broker crash or timeout), the database **may already have executed**
the SQL. Replaying the same INSERT/UPDATE/DELETE could modify data twice.
The driver therefore returns an `*OperationalError` explaining that the
outcome is unknown and marks the physical connection unusable. It does
**not** return `driver.ErrBadConn` after a successful or partial send,
because `database/sql` can automatically retry that sentinel.

A write that accepted **zero bytes** before failing may return
`driver.ErrBadConn` so `database/sql` can safely retry on a fresh
connection. This distinction is about what the *socket accepted*, not
proof of transaction commit. For a business operation whose execution
status is unknown, inspect authoritative application state or use a
transaction/idempotency key before a manual retry. Do **not** blindly
resend a write based only on its error. A later, separate operation can
use a fresh connection.

The failure classification is covered by fake-CAS regression tests and
the regular integration matrix; a genuine interrupted write on a live
broker is still a separate failure-injection test.

### `malformed CAS reply` error

Symptoms: a query, `rows.Next()`, `Commit`, `Rollback`, `Ping` or the first
connection of a `*sql.DB` returns an error containing `malformed CAS reply`, for example
`column count -1 ... does not fit the ... bytes remaining` or
`DATA_LENGTH ... exceeds the maximum response size`.

The driver checks the lengths and counts in a CAS reply against the bytes the
reply actually holds before it allocates or slices anything, and rejects a
reply header that declares more than 2,147,483,647 bytes (the CAS writes the
length as a signed 32-bit integer). Each value in a result row is read at
exactly the size the reply declares for it; a value whose size does not fit
its column type (for example an INTEGER that is not 4 bytes) fails the reply,
so it cannot shift the columns after it. A reply that fails these
checks comes from a broken or incompatible CAS, a proxy that corrupted the
stream, or something that is not a CUBRID broker on that port.

For a reply to a query, `rows.Next()`, `Commit` or `Rollback`, the driver
returns an error that `errors.As` matches as `*OperationalError`, and retires
the physical connection. It does not return `driver.ErrBadConn`, because the
request had already been sent and its outcome is unknown (see above). A pooled `*sql.DB` call then uses a new connection for the next
operation. A reserved connection stays bound to the retired one: further calls
on that `*sql.Conn` or `*sql.Tx` fail, so close the `*sql.Conn` (or end the
`*sql.Tx`) and take a new one from the pool. `Ping`, which changes nothing on
the server, returns an error matching `driver.ErrBadConn`.

A malformed reply to the `CHECK_CAS` probe that the driver sends before a
request when the CAS reported its transaction finished is handled differently: the driver treats it
as a dead CAS and opens a new CAS session on the same connection, as it does
for a CAS that dropped the session. Nothing is reported if that succeeds;
if it fails, the error describes the failed reconnect, not a malformed reply.

Check that the DSN points at a CUBRID broker port and that nothing between the
client and the broker rewrites traffic. If it persists against a real broker,
report it with the broker version and the failing statement.

### Prepared statement fails after a broker restart

Symptoms: after `cubrid broker restart`, a CAS restart or a dropped CAS
connection, a statement from `sql.Conn.PrepareContext` or `tx.Prepare` returns
`driver: bad connection` or `sql: connection is already closed`, or
`rows.Next()` stops with `result set was opened on an earlier physical session`.

When the CAS stops answering, the driver opens a new CAS session on the same
`database/sql` connection. Prepared statement handles and server cursors belong
to the session that created them, and the new session numbers its own handles
from the start, so an old handle number can name a different statement there.
cubrid-go therefore never sends an old handle on a new session:

- `stmt.Exec` / `stmt.Query`, with or without arguments, return
  `driver.ErrBadConn` before anything is sent. One exception: a call with
  arguments made while rows from the same statement are still open prepares a
  temporary handle on the current session, so it can succeed after a
  reconnect instead of returning `driver.ErrBadConn`. For a statement from `db.Prepare`, `database/sql`
  discards the connection and prepares the statement again on another one, so
  the call succeeds without application changes.
- A statement bound to one connection (`sql.Conn`, `sql.Tx`) cannot move to
  another connection. Prepare it again on a new connection or transaction and
  retry. While that connection has open `Rows`, such a statement returns an
  ordinary error instead (`the statement belongs to an earlier physical session
  and was not executed`): on `driver.ErrBadConn`, `database/sql` would close the
  `sql.Conn` at once and wait for those `Rows`, so the call would never return.
  The statement was not sent, and the connection stays usable. A broken
  connection (rather than a replaced session) still returns
  `driver.ErrBadConn`, so close or drain open `Rows` before further calls there.
- `rows.Next()` on a result set opened before the reconnect returns an
  `*OperationalError` when another statement on the same connection has already
  reconnected, because rows already read cannot be retried. Without such a
  statement the dead session is still in a transaction, so `rows.Next()` fails
  with `driver: bad connection` instead. In both cases, run the query again.
- `stmt.Close()` and `rows.Close()` release nothing on the new session.

A schema change (for example `ALTER TABLE` on a table a prepared statement
reads) does not need this: the server reports that its plan for the handle is
no longer valid before running the statement, and the driver prepares the
statement again on the same session and runs it. This applies to the
statement's own handle; a call made while rows from the same statement are
still open prepares a fresh temporary handle. It succeeds when that fresh plan
is valid, and returns the error only if the temporary plan becomes invalid
before its own execution; in that case run the call again.

## Query Issues

### Expected N bind args, got M

**Error**: `statement has 3 parameter placeholders but 2 arguments were given`
(through `database/sql`, a prepared statement reports
`sql: expected 3 arguments, got 2` instead; `InterpolateArgs` reports
`cubrid: expected 3 bind args, got 2`)

The number of `?` placeholders doesn't match the number of arguments:

```go
// WRONG: 3 placeholders but only 2 args
db.Query("SELECT * FROM t WHERE a = ? AND b = ? AND c = ?", val1, val2)

// CORRECT
db.Query("SELECT * FROM t WHERE a = ? AND b = ? AND c = ?", val1, val2, val3)
```

### The text holds more than one statement

**Error**: `cubrid: [-1] the text holds more than one statement, and nothing was executed: ...`

With arguments, or in a prepared statement, CUBRID runs only the first statement of a text. The driver returns this error instead of dropping the others. GORM with `PrepareStmt: true` prepares every text, so it reports the error without arguments too. The exception is `db.Raw(...).Row()`, which panics; see [Raw SQL](GORM.md#raw-sql).

```go
// WRONG
db.Exec("DELETE FROM a WHERE id = ?; DELETE FROM b WHERE id = ?", id, id)

// CORRECT: one call per statement, in a transaction if they belong together
tx.Exec("DELETE FROM a WHERE id = ?", id)
tx.Exec("DELETE FROM b WHERE id = ?", id)
```

See [Several statements with arguments](API_REFERENCE.md#several-statements-with-arguments).

### Unsupported value type

**Error**: `cubrid: unsupported value type <type>`

cubrid-go only accepts these Go types as parameters:
- `nil`, `bool`, `int64`, `float64`, `string`, `[]byte`, `time.Time`

```go
// WRONG: int32 is not supported
db.Exec("INSERT INTO t (val) VALUES (?)", int32(42))

// CORRECT: use int64
db.Exec("INSERT INTO t (val) VALUES (?)", int64(42))

// CORRECT: database/sql auto-converts standard types
db.Exec("INSERT INTO t (val) VALUES (?)", 42)  // int → int64 by database/sql
```

### LastInsertId returns 0

`LastInsertId()` returns the first `AUTO_INCREMENT` value that the `INSERT` generated, and 0 if it generated none:

```go
result, _ := db.Exec("INSERT INTO t (name) VALUES (?)", "test")
id, _ := result.LastInsertId()
```

`id` is 0 if

- the table has no `AUTO_INCREMENT` column,
- the statement gives the column a value of its own, or
- `ON DUPLICATE KEY UPDATE` updated a row instead of inserting one.

Earlier releases returned the id of an earlier `INSERT` in these cases. For a text with several statements, and for an `INSERT ... SELECT` that fills the `AUTO_INCREMENT` column, `LastInsertId()` returns an error. The full list, and the cases that the driver cannot tell apart, are in [LastInsertId](API_REFERENCE.md#lastinsertid).

### Numeric precision loss

`NUMERIC` and `MONETARY` values are returned as `string` or `float64`. For financial calculations requiring exact precision, use `string` and parse manually:

```go
var priceStr string
db.QueryRow("SELECT CAST(price AS VARCHAR) FROM products WHERE id = ?", 1).Scan(&priceStr)
// Parse priceStr with decimal library for exact arithmetic
```

### Date/time values are returned as time.Time (UTC)

CUBRID `DATE`, `TIME`, `TIMESTAMP`, and `DATETIME` columns are returned as `time.Time`, and the driver normalizes them to UTC:

```go
var eventTime time.Time
db.QueryRow("SELECT event_date FROM events WHERE id = 1").Scan(&eventTime)
// eventTime.Location() == time.UTC
```

---

## Transaction Issues

### A migration failed midway

Outside a transaction, each DDL statement commits by itself, so the statements before the failed one stay in effect.

**Solution**: Run the migration in a transaction. CUBRID does not commit DDL by itself there, so a rollback undoes the schema changes and the rows written before them:

```go
tx, err := db.Begin()
if err != nil {
    return err
}
defer tx.Rollback() // does nothing after a commit
if _, err := tx.Exec("CREATE TABLE t2 (id INT)"); err != nil {
    return err
}
if _, err := tx.Exec("INSERT INTO t2 (id) VALUES (?)", 1); err != nil {
    return err // t2 is gone
}
return tx.Commit()
```

This was tested on CUBRID 11.4 for `CREATE TABLE`, an added column, `DROP INDEX` and `DROP TABLE`.

### Connection left in non-autocommit mode

If a transaction is started but neither committed nor rolled back (e.g., due to a panic), its connection never goes back to the pool, and the transaction keeps its locks.

**Solution**: Always use `defer tx.Rollback()`:

```go
tx, _ := db.Begin()
defer tx.Rollback() // No-op if committed, safety net for panics

tx.Exec("INSERT INTO t (val) VALUES (?)", 1)
tx.Commit()
```

When a transaction ends, the connection returns to the autocommit mode its
DSN configured. With `?autocommit=false`, statements outside a `*sql.Tx`
therefore stay in an open transaction. Before this was fixed
([#107](https://github.com/cubrid-lab/cubrid-go/issues/107)), such a
connection switched to autocommit after its first transaction.

### A change is gone with autocommit=false

`db.Exec` succeeds, but the change is not there afterwards. With
`?autocommit=false` nothing commits a statement outside a `*sql.Tx`. When the
call ends, the driver closes the connection, and the server rolls the change
back. The same happens to the tables of a GORM `AutoMigrate`.

**Solution**: use a `*sql.Tx` (`db.Transaction` in GORM), or leave `autocommit`
at its default, `true`. See
[`autocommit=false`](API_REFERENCE.md#autocommitfalse).

---

## GORM Issues

### unsupported ON CONFLICT

The dialector sends GORM's `OnConflict` as `INSERT ... ON DUPLICATE KEY UPDATE`. An error such as

```
cubrid: unsupported ON CONFLICT: a conflict target other than the primary key is not supported
```

means that CUBRID has no such form. Nothing was sent. CUBRID updates the row on a clash with any unique key of the table; if that is what you want, remove `Columns`. [Upserts](GORM.md#upserts) lists the rules.

cubrid-go v0.3.0 and earlier drop `OnConflict` silently and send a plain `INSERT`. There, use raw SQL and bind the value twice:

```go
db.Exec(`
    INSERT INTO users (email, name) VALUES (?, ?)
    ON DUPLICATE KEY UPDATE name = ?
`, email, name, name)
```

### Existing row, whose primary key is not known

```
cubrid: a new row for countries has the same unique key as an existing row, whose primary key is not known, so City.Country cannot be linked; load the existing row and link that
```

You saved a record together with a new related record that is already in the table under a unique key. GORM would write the foreign key 0. Load the existing row and link that one: see [Related records that are already there](GORM.md#related-records-that-are-already-there).

### Limit or Order on Update and Delete

cubrid-go v0.3.0 and earlier drop `Limit` and `Order` on `Update` and `Delete`, so **every matching row changes**. Later versions apply them, or return an error for a form that CUBRID cannot run: see [Limited updates and deletes](GORM.md#limited-updates-and-deletes).

### transaction has already been committed or rolled back, after a nested transaction

The rollback to the savepoint of a nested `db.Transaction` failed, so the dialector rolled back the whole transaction. It is not committed: run it again. A usual cause is a context that ended while a statement of the nested transaction was running. See [Nested Transactions and Savepoints](GORM.md#nested-transactions-and-savepoints).

### BOOLEAN field stored as SMALLINT

CUBRID (older versions) has no native `BOOLEAN` type. GORM `bool` fields become `SMALLINT`:

```go
type Setting struct {
    Enabled bool // DDL: "enabled" SMALLINT
}

// Query with 0/1 in raw SQL
db.Where("enabled = ?", 1).Find(&settings)

// GORM handles Go bool → 0/1 conversion automatically
db.Where("enabled = ?", true).Find(&settings) // also works
```

### AutoMigrate fails on existing table

If the table already exists with a different schema, AutoMigrate adds missing columns but cannot modify existing ones. For schema changes to existing columns:

```go
// Manual migration
db.Exec("ALTER TABLE users MODIFY COLUMN email VARCHAR(500)")
```

### AutoMigrate warns that a column is not what the model says

```
cubrid: column "events"."report" is VARCHAR(256), but the model says varchar(100000); AutoMigrate does not change it
```

The model was changed after the column was created, the table was not created by AutoMigrate, or it comes from cubrid-go v0.3.0 or earlier, which ignored `type:` tags. AutoMigrate does not change such a column. See [Columns that differ from the model](GORM.md#columns-that-differ-from-the-model).

### AutoMigrate cannot create a foreign key (error -921)

The foreign key and the key that it refers to have different types. Usually the key column was created by cubrid-go v0.3.0 or earlier without its `type:` tag. See [Columns created without their type tag](GORM.md#columns-created-without-their-type-tag).

### AUTOINCREMENT vs AUTO_INCREMENT

GORM's base migrator may emit `AUTOINCREMENT` (SQLite style). The cubrid-go `FullDataTypeOf` automatically replaces it with CUBRID's `AUTO_INCREMENT`:

```go
// This is handled automatically — no action needed
// GORM: "id" INTEGER AUTOINCREMENT
// cubrid-go fixes to: "id" INTEGER AUTO_INCREMENT
```

### Empty DEFAULT clause in DDL

GORM's base migrator may add `DEFAULT ` (with trailing space) for auto-increment fields. The cubrid-go `FullDataTypeOf` strips this automatically:

```go
// GORM base: "id" INTEGER AUTO_INCREMENT DEFAULT
// cubrid-go fixes to: "id" INTEGER AUTO_INCREMENT
```

---

## Type Issues

### BLOB/CLOB handling

cubrid-go does not read LOB content yet. A `BLOB` or `CLOB` cell holds the
server's LOB *locator*, not the stored bytes, so reading a non-NULL value
returns an error such as
`cubrid: column "body": CLOB content cannot be read yet; select CLOB_TO_CHAR(column) instead`.
The connection stays usable, and a NULL column still scans as NULL. See
[#115](https://github.com/cubrid-lab/cubrid-go/issues/115).

To read the content now, convert it on the server in the query. CUBRID's
`CLOB_TO_CHAR()` returns a CLOB's content as a character string and
`BLOB_TO_BIT()` returns a BLOB's content as `BIT VARYING`; the driver decodes
both as ordinary values (`string` and `[]byte`). The value is limited to the maximum length of the
target type.

```go
// body is a CLOB column. Check the error: a missing row (sql.ErrNoRows) or a
// failed conversion leaves text empty.
var text string
if err := db.QueryRow("SELECT CLOB_TO_CHAR(body) FROM docs WHERE id = ?", 1).Scan(&text); err != nil {
    return err
}

var raw []byte
if err := db.QueryRow("SELECT BLOB_TO_BIT(content) FROM docs WHERE id = ?", 1).Scan(&raw); err != nil {
    return err
}
```

### SET/MULTISET/SEQUENCE columns

The driver does not decode collection values yet. `ColumnTypeDatabaseTypeName`
reports `SET`, `MULTISET` or `SEQUENCE`, and reading a value returns
`cubrid: column "tags": SET values are not supported yet`; the connection
stays usable. A collection literal such as `{1,2,3}` is a `SEQUENCE`. CUBRID
cannot cast a collection to a string, but `TABLE()` returns its elements as
rows:

```go
rows, err := db.Query(`SELECT p.id, t.tag FROM products p, TABLE(p.tags) AS t(tag) WHERE p.id = ?`, 1)
```

### MONETARY type

MONETARY values are returned as `float64`:

```go
var price float64
db.QueryRow("SELECT price FROM products WHERE id = 1").Scan(&price)
```

### No native BOOLEAN

CUBRID maps booleans to `SMALLINT` (0/1). The driver handles `bool` → `0`/`1` conversion in parameters automatically.

---

## Performance Issues

### Slow queries with large result sets

cubrid-go fetches results in batches of 100 rows by default. For very large result sets, the round-trips may add latency.

**Optimization strategies**:

```go
// Use LIMIT to reduce result size
db.Query("SELECT * FROM large_table LIMIT 1000")

// Process rows one at a time (streaming)
rows, _ := db.Query("SELECT * FROM large_table")
defer rows.Close()
for rows.Next() {
    // Process each row immediately
}
```

### Connection pool exhaustion

Symptoms: queries hang or return `driver.ErrBadConn`.

```go
db, err := sql.Open("cubrid", dsn)
if err != nil {
    log.Fatal(err)
}

// Set pool limits
db.SetMaxOpenConns(25)   // Prevent unlimited connections
db.SetMaxIdleConns(5)    // Keep some warm connections
db.SetConnMaxLifetime(30 * time.Minute)

// ALWAYS close rows, statements, and connections
rows, _ := db.Query("SELECT ...")
defer rows.Close()       // Don't forget this!
```

### High memory usage on large fetches

The driver buffers fetched rows in memory. For tables with millions of rows:

```go
// BAD: loads everything into memory
rows, _ := db.Query("SELECT * FROM huge_table")

// GOOD: paginate
for offset := 0; ; offset += 1000 {
    rows, _ := db.Query("SELECT * FROM huge_table LIMIT 1000 OFFSET ?", offset)
    // ... process batch
    rows.Close()
    if /* no more rows */ { break }
}
```

---

## Security Considerations

### Parameter binding

cubrid-go sends query arguments as bound values next to the SQL, for prepared
statements and direct `db.Query`/`db.Exec` calls alike. Nothing is escaped or
interpolated, a value cannot change the statement, and the server's
`no_backslash_escapes` setting does not matter. Always use parameterized
queries — never string concatenation.

```go
// SAFE: uses parameterized query
db.Query("SELECT * FROM users WHERE name = ?", userInput)

// DANGEROUS: SQL injection risk!
db.Query("SELECT * FROM users WHERE name = '" + userInput + "'")
```

### SQL injection prevention

`FormatValue()` and `InterpolateArgs()` format values as SQL literals for
logging only; their output assumes `no_backslash_escapes=yes` and is not meant
to be executed. For maximum safety:

1. **Always use `?` placeholders** for user-controlled values
2. **Never use `fmt.Sprintf`** to build SQL with user input
3. **Validate input** at the application layer before passing to queries

---

## Docker / Development Environment

### Setting up a test CUBRID instance

```bash
# Create docker-compose.yml
cat > docker-compose.yml <<EOF
services:
  cubrid:
    image: cubrid/cubrid:11.4
    container_name: cubrid-test
    ports:
      - "33000:33000"
    environment:
      CUBRID_DB: testdb
EOF

# Start
docker compose up -d

# Wait for readiness (CUBRID takes ~10 seconds to initialize)
sleep 15

# Test connection
go run -mod=mod main.go
```

### Container won't start

**Check logs**:

```bash
docker compose logs cubrid
```

**Common issues**:

1. **Port 33000 already in use**
   ```bash
   # Find what's using the port
   lsof -i :33000

   # Use a different port
   ports:
     - "33001:33000"
   ```

2. **Not enough memory** — CUBRID needs at least 512MB
   ```yaml
   services:
     cubrid:
       deploy:
         resources:
           limits:
             memory: 1G
   ```

3. **Volume permission issues**
   ```bash
   # Remove old volumes
   docker compose down -v
   docker compose up -d
   ```
