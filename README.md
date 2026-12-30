<!-- CUBRID-LAB-ICON:START -->
<p align="center">
  <a href="https://github.com/cubrid-lab/brand"><img src="https://raw.githubusercontent.com/cubrid-lab/brand/e55990a6a0b2c3b0d133985951d41e42b62a8588/dist/icons/cubrid-go.svg" alt="CUBRID Lab Driver icon (Go)" width="120"></a>
</p>
<!-- CUBRID-LAB-ICON:END -->

# cubrid-go

**Pure Go database driver for CUBRID** — `database/sql` interface, no CGO required, plus a GORM dialector in a separate module.

<!-- BADGES:START -->
[![Go Reference](https://pkg.go.dev/badge/github.com/cubrid-lab/cubrid-go.svg)](https://pkg.go.dev/github.com/cubrid-lab/cubrid-go)
[![v0.3.0](https://img.shields.io/badge/version-v0.3.0-blue.svg)](https://github.com/cubrid-lab/cubrid-go/releases)
[![Go 1.21+](https://img.shields.io/badge/go-1.21%2B-00ADD8.svg)](https://go.dev)
[![CI](https://github.com/cubrid-lab/cubrid-go/actions/workflows/ci.yml/badge.svg)](https://github.com/cubrid-lab/cubrid-go/actions/workflows/ci.yml)
[![license](https://img.shields.io/github/license/cubrid-lab/cubrid-go)](https://github.com/cubrid-lab/cubrid-go/blob/main/LICENSE)
[![GitHub stars](https://img.shields.io/github/stars/cubrid-lab/cubrid-go)](https://github.com/cubrid-lab/cubrid-go)
<!-- BADGES:END -->

## Why cubrid-go?

| | cubrid-go | CCI (C interface) |
|:---|:---|:---|
| **CGO Required** | No — pure Go | Yes |
| **Cross-compilation** | `GOOS=linux GOARCH=arm64 go build` | Requires C toolchain |
| **database/sql** | Native interface | Wrapper needed |
| **GORM Support** | Dialector module in this repository | Not available |
| **Connection Pool** | Go standard (`database/sql`) | Manual management |
| **Deployment** | Single binary | Shared library dependency |

cubrid-go speaks the CUBRID CAS protocol directly over TCP. No shared libraries, no CGO, no external libraries in the driver module (GORM is only required by the separate `dialector` module, [#112](https://github.com/cubrid-lab/cubrid-go/issues/112)) — just `go get` and start coding.

## Installation

```bash
go get github.com/cubrid-lab/cubrid-go
```

**Requirements**: Go 1.21+

The driver module depends only on the Go standard library. The GORM dialector is a separate module, so only programs that use it download GORM:

```bash
go get github.com/cubrid-lab/cubrid-go/dialector
```

> **Upgrading a GORM program from v0.3.0 or earlier:** in releases after v0.3.0, the `dialector` package is no longer part of the driver module. The import path `github.com/cubrid-lab/cubrid-go/dialector` and its API are unchanged, but the module must be required on its own. If `go build` reports `no required module provides package github.com/cubrid-lab/cubrid-go/dialector`, run `go get github.com/cubrid-lab/cubrid-go/dialector` (or `go mod tidy`). See [the GORM guide](docs/GORM.md#upgrading-from-v030-or-earlier).

> **Import path change:** the module path is `github.com/cubrid-lab/cubrid-go` starting with v0.3.0. v0.2.1 and earlier are published as `github.com/cubrid-labs/cubrid-go`. See the [upgrade notes](docs/releases/v0.3.0.md#upgrade-notes) to migrate.

## Quick Start

### database/sql

```go
package main

import (
    "database/sql"
    "fmt"
    "log"

    _ "github.com/cubrid-lab/cubrid-go"
)

func main() {
    db, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
    if err != nil {
        log.Fatal(err)
    }
    defer db.Close()

    // Verify connection
    if err := db.Ping(); err != nil {
        log.Fatal(err)
    }
    fmt.Println("Connected to CUBRID!")

    // Query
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
}
```

### GORM

Requires `go get github.com/cubrid-lab/cubrid-go/dialector` (see [Installation](#installation)).

```go
package main

import (
    "fmt"
    "log"

    "gorm.io/gorm"
    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
)

type Athlete struct {
    Code       int    `gorm:"primaryKey;autoIncrement"`
    Name       string `gorm:"size:40;not null"`
    NationCode string `gorm:"size:3"`
    Gender     string `gorm:"size:1"`
    Event      string `gorm:"size:40"`
}

func main() {
    db, err := gorm.Open(cubrid.Open("cubrid://dba:@localhost:33000/demodb"), &gorm.Config{})
    if err != nil {
        log.Fatal(err)
    }

    // Auto-migrate creates the table if it doesn't exist
    db.AutoMigrate(&Athlete{})

    // Create
    db.Create(&Athlete{Name: "Hong Gildong", NationCode: "KOR", Gender: "M", Event: "Marathon"})

    // Read
    var athletes []Athlete
    db.Where("nation_code = ?", "KOR").Find(&athletes)
    for _, a := range athletes {
        fmt.Printf("%s - %s\n", a.Name, a.Event)
    }

    // Update
    db.Model(&Athlete{}).Where("name = ?", "Hong Gildong").Update("event", "Sprint")

    // Delete
    db.Delete(&Athlete{}, "nation_code = ?", "ZZZ")
}
```

## DSN Format

```
cubrid://[user[:password]]@host[:port]/database[?autocommit=true&timeout=30s&readTimeout=0&tls=false]
```

| Parameter    | Default     | Description                         |
|:-------------|:------------|:------------------------------------|
| `host`       | `localhost` | CUBRID broker host                  |
| `port`       | `33000`     | CUBRID broker port                  |
| `database`   | *(required)* | Target database name               |
| `user`       | `""`        | Database user                       |
| `password`   | `""`        | Database password                   |
| `autocommit` | `true`      | Enable/disable auto-commit. With `false`, a change outside a `*sql.Tx` or `*sql.Conn` is rolled back ([details](docs/API_REFERENCE.md#autocommitfalse)) |
| `timeout`    | `30s`       | Timeout for connecting, the session check and the reconnect handshake ([Go duration](https://pkg.go.dev/time#ParseDuration)); `0` disables it |
| `readTimeout` | `0` (no bound) | Wait limit for `FETCH`, `Commit` and `Rollback` replies, which take no context; set it above your slowest commit or rollback |
| `tls`        | `false`     | `true` requires TLS with a verified certificate; never falls back to a plain connection ([details](docs/TLS_TRANSPORT.md)) |
| `tlsCA`      | system roots | PEM file with the CA certificates to trust |
| `tlsServerName` | the host | Name to verify in the certificate, when it differs from the host |

**Examples**:

```go
// Local development
"cubrid://dba:@localhost:33000/demodb"

// Remote with credentials
"cubrid://admin:secret@db.example.com:33000/production"

// Manual transaction mode
"cubrid://dba:@localhost:33000/demodb?autocommit=false"

// Custom timeout
"cubrid://dba:@localhost:33000/demodb?timeout=60s"

// TLS to a broker with SSL=ON, with a private CA
"cubrid://admin:secret@db.example.com:33000/production?tls=true&tlsCA=/etc/ssl/cubrid-ca.pem"
```

## Connection Pooling

`cubrid-go` uses Go's standard `database/sql` pool, so the usual pool tuning APIs work as expected.

```go
package main

import (
    "context"
    "database/sql"
    "log"
    "time"

    _ "github.com/cubrid-lab/cubrid-go"
)

func main() {
    db, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
    if err != nil {
        log.Fatal(err)
    }
    defer db.Close()

    // Configure the shared connection pool.
    db.SetMaxOpenConns(25)
    db.SetMaxIdleConns(5)
    db.SetConnMaxLifetime(5 * time.Minute)
    db.SetConnMaxIdleTime(1 * time.Minute)

    // Verify that the broker is reachable before serving traffic.
    ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
    defer cancel()

    if err := db.PingContext(ctx); err != nil {
        log.Fatal(err)
    }
}
```

### Pool settings

- `SetMaxOpenConns(25)`: caps the total number of open connections. Start with a conservative number and scale up only if your broker and workload need it.
- `SetMaxIdleConns(5)`: keeps a small number of warm idle connections ready for bursts without holding on to the full pool.
- `SetConnMaxLifetime(5 * time.Minute)`: rotates long-lived connections so stale sessions do not accumulate forever.
- `SetConnMaxIdleTime(1 * time.Minute)`: closes connections that have been idle for too long, which is useful for spiky traffic.

### Recommended starting point

For a typical web service, a good baseline is:

- `MaxOpenConns`: `10` to `25`
- `MaxIdleConns`: `2` to `5`
- `ConnMaxLifetime`: `5m` to `30m`
- `ConnMaxIdleTime`: `1m` to `5m`

Measure under production-like load and adjust from there. If requests begin queueing on the Go side, raise `MaxOpenConns` carefully. If the database is saturated, lower it.

### CUBRID-specific notes

- The pool limit should stay below the available CUBRID broker worker capacity. Setting `MaxOpenConns` higher than the broker can actually serve only shifts contention downstream.
- `PingContext()` is a good readiness or startup check because it fails fast when the broker is unavailable (an invalid DSN is already an error of `sql.Open`). Its context also bounds the dial and the handshake of a connection that it opens itself. On an existing pooled connection it sends `GET_DB_VERSION` and honors the context's deadline and cancellation. If that connection is dead and cannot reconnect, `PingContext` returns an error matching `driver.ErrBadConn` and the connection is discarded from the pool; `database/sql` does not retry the ping, so the next call uses a new connection. A connection interrupted by a canceled or timed-out request is also discarded rather than reused.
- If your deployment has multiple application instances, size the pool per instance, not just per service. For example, `25` open connections across `4` replicas can become `100` broker sessions.
- Each pooled connection is one CAS session and runs one request at a time; goroutines run in parallel on different connections. `*sql.DB` is safe for concurrent use, and an automatic reconnect affects only the connection whose request triggered it. If you close a statement prepared on a `Tx` or `sql.Conn` while its `Rows` are open, the driver keeps the server handle until those rows are closed, so they still return their own rows ([#86](https://github.com/cubrid-lab/cubrid-go/issues/86)); closing `Rows` before their statement remains the simplest pattern. `QueryContext`, `ExecContext`, `PingContext`, `PrepareContext` and `Stmt.ExecContext`/`Stmt.QueryContext` honor context cancellation, and so does fetching more rows (`Rows.Next`) with the query's context. `Commit` and `Rollback` take no context. Their request is bounded only if the DSN sets `readTimeout`, which is off by default; the short exchanges around it use `timeout`. See [Concurrency](docs/CONCURRENCY.md) for the full contract.

## Supported Features

| Feature | Status | Notes |
|:--------|:-------|:------|
| Pure TCP (no shared library) | ✅ | No CGO; the driver module requires only the standard library |
| `database/sql` driver | ✅ | Full interface |
| Parameterized queries (`?`) | ✅ | Values are bound, never interpolated ([details](docs/API_REFERENCE.md#parameter-binding)) |
| Transactions (`Begin/Commit/Rollback`) | ✅ | GORM: a nested transaction uses a [savepoint](docs/GORM.md#nested-transactions-and-savepoints) |
| GORM dialector | ✅ | Models, migrations, CRUD; separate module `github.com/cubrid-lab/cubrid-go/dialector` |
| GORM AutoMigrate | ✅ | Create tables, add columns; `type:` tags are sent as written ([rules](docs/GORM.md#the-type-tag)) |
| Server-side cursor / lazy fetch | ✅ | Batches of 100 rows |
| Result streaming (FETCH) | ✅ | Memory-efficient |
| Last insert ID | ✅ | The first key that the `INSERT` itself generated ([details](docs/API_REFERENCE.md#lastinsertid)) |
| Connection pool | ✅ | Go standard `database/sql` |
| Connection health check (Ping) | ✅ | Via `GET_DB_VERSION` (`driver.Pinger`) |
| LOB (BLOB/CLOB) | ❌ | Content is not read yet: reading a value returns an error ([#115](https://github.com/cubrid-lab/cubrid-go/issues/115)) |
| GORM `TranslateError` | ✅ | `ErrDuplicatedKey` and `ErrForeignKeyViolated` ([rules](docs/GORM.md#constraint-errors)) |
| Timezone-aware types | ✅ | `TIMESTAMPTZ`, `TIMESTAMPLTZ`, `DATETIMETZ`, `DATETIMELTZ` read as `time.Time` |
| GORM row locks | ✅ | `FOR UPDATE [OF table]`; `FOR SHARE`, `NOWAIT` and `SKIP LOCKED` return an error ([rules](docs/GORM.md#row-locks)) |
| ON CONFLICT / UPSERT | ✅ | GORM: sent as `ON DUPLICATE KEY UPDATE` ([rules](docs/GORM.md#upserts)). SQL: write `ON DUPLICATE KEY UPDATE` |

## Type Mapping

### Go → CUBRID (Parameters)

Arguments are sent as bound values next to the SQL, for prepared statements
and for direct `db.Query`/`db.Exec` calls alike; the SQL text is never
rewritten, so quotes, backslashes and the server's `no_backslash_escapes`
setting do not affect them. A value the driver cannot bind is an error; it is
never interpolated instead. A call with arguments takes one statement; a text with
[several statements](docs/API_REFERENCE.md#several-statements-with-arguments)
is an error, and nothing runs.

| Go Type | Bound as | Notes |
|:--------|:---------|:------|
| `nil` | `NULL` | |
| `bool` | `SMALLINT` 1 / 0 | CUBRID has no BOOLEAN |
| `int64` | `BIGINT` | |
| `float64` | `DOUBLE` | NaN and infinities are rejected (`*cubrid.ProgrammingError`) |
| `string` | `STRING` | Stored as given; for exact decimals pass a string such as `"123.4500"` |
| `[]byte` | `BIT VARYING` | An empty slice stores `X''` |
| `time.Time` | `DATETIME` | UTC, millisecond precision, years 1–9999 |

See [Parameter Binding](docs/API_REFERENCE.md#parameter-binding) for details.

### CUBRID → Go (Results)

| CUBRID Type | Go Type |
|:------------|:--------|
| `SMALLINT`, `INTEGER`, `BIGINT` | `int64` |
| `FLOAT`, `DOUBLE`, `MONETARY` | `float64` |
| `NUMERIC` | `string` |
| `CHAR`, `VARCHAR`, `STRING` | `string` |
| `DATE`, `TIME`, `DATETIME`, `TIMESTAMP` | `time.Time` (UTC) |
| `BIT`, `BIT VARYING` | `[]byte` |
| `BLOB`, `CLOB` | not supported yet: reading a non-NULL value returns an error; convert with `BLOB_TO_BIT` / `CLOB_TO_CHAR` ([#115](https://github.com/cubrid-lab/cubrid-go/issues/115)) |
| `TIMESTAMPTZ`, `TIMESTAMPLTZ`, `DATETIMETZ`, `DATETIMELTZ` | `time.Time` in the value's own zone |
| `SET`, `MULTISET`, `SEQUENCE` | not supported yet: reading one returns an error (planned [Go mapping](docs/DRIVER_CONTRACT.md#collections)) |

## GORM Type Mapping

| GORM Field Type | CUBRID SQL Type |
|:----------------|:----------------|
| `Bool` | `SMALLINT` |
| `Int` (≤16 bits) | `SMALLINT` |
| `Int` (≤32 bits) | `INTEGER` |
| `Int` (>32 bits) | `BIGINT` |
| `Float` (≤32 bits) | `FLOAT` |
| `Float` (>32 bits) | `DOUBLE` |
| `String` | `VARCHAR(n)` (default 256) |
| `String` (very large) | `STRING` |
| `Time` | `DATETIME` |
| `Bytes` | `BLOB` (cannot be read back yet: use `type:BIT VARYING`, [#115](https://github.com/cubrid-lab/cubrid-go/issues/115)) |
| Auto-increment (≤32) | `INTEGER AUTO_INCREMENT` |
| Auto-increment (>32) | `BIGINT AUTO_INCREMENT` |
| Any, with a `type:` tag | the type in the tag ([rules](docs/GORM.md#the-type-tag)) |

## Error Types

```go
import "github.com/cubrid-lab/cubrid-go"

// Base error
var cubridErr *cubrid.CubridError

// Constraint violation (unique, foreign key, NOT NULL)
var integrityErr *cubrid.IntegrityError

// SQL syntax error, missing table/column
var progErr *cubrid.ProgrammingError

// Network/connection failure
var opErr *cubrid.OperationalError

// Use errors.As for type checking
if errors.As(err, &integrityErr) {
    fmt.Printf("Constraint violation: code=%d msg=%s\n", integrityErr.Code, integrityErr.Message)
}

// errors.As with *cubrid.CubridError matches every subtype too
if errors.As(err, &cubridErr) {
    fmt.Printf("CUBRID error: code=%d indicator=%d\n", cubridErr.Code, cubridErr.Indicator)
}
```

The type comes from the error code the server reports (with the CAS/database
server indicator), not from the message text; see
[Error Types](docs/API_REFERENCE.md#error-types) for the codes.

## Architecture

```mermaid
flowchart TD
    A[Application] --> B[cubrid-go database/sql driver]
    B --> C[CAS Protocol net.Conn]
    C --> D[CUBRID Server]
```

```mermaid
flowchart TD
    R[cubrid-go/] --> C1[constants.go\nCAS protocol constants function codes, data types]
    R --> C2[packet.go\nPacketWriter / PacketReader big-endian binary codec]
    R --> C3[protocol.go\nHigh-level packet builders and parsers]
    R --> C4[errors.go\nCubridError, IntegrityError, ProgrammingError, OperationalError]
    R --> C5[types.go\nFormatValue Go to CUBRID type conversion]
    R --> C6[conn.go\nTCP connection + two-step broker handshake]
    R --> C7[stmt.go\ndatabase/sql Stmt PrepareAndExecute FC=41]
    R --> C11[insert.go\nLastInsertId and Exec results]
    R --> C8[rows.go\ndatabase/sql Rows lazy server-side cursor FC=8]
    R --> C9[tx.go\ndatabase/sql Tx COMMIT / ROLLBACK FC=1]
    R --> C10[driver.go\nDriver registration + DSN parser]
    R --> C11[connector.go\nConfig + Connector for sql.OpenDB]
    R --> D[dialector/ separate Go module]
    D --> D1[cubrid.go\nGORM Dialector + Migrator]
```

## Protocol Notes

cubrid-go speaks the CUBRID CAS (Client Application Server) protocol directly over TCP. The two-step connection sequence is:

1. **Broker handshake** — connect to `host:port`, send a 10-byte magic string, receive a redirected CAS port.
2. **Open database** — connect to the CAS port, send credentials (628 bytes), receive session info.

All subsequent requests use the `PREPARE_AND_EXECUTE` (function code 41) combined packet, and large result sets are streamed back via `FETCH` (function code 8).

## Documentation

| Document | Description |
|:---------|:------------|
| [API Reference](docs/API_REFERENCE.md) | Complete `database/sql` driver API, DSN format, type mapping, error types, protocol details |
| [GORM Guide](docs/GORM.md) | GORM dialector setup, models, migrations, CRUD, transactions, querying, schema inspection |
| [Troubleshooting](docs/TROUBLESHOOTING.md) | Connection, query, transaction, GORM, type, and performance issues with solutions |
| [Driver contract](docs/DRIVER_CONTRACT.md) | Interfaces and ownership, recovery and retry rules, value mapping, verification matrix |
| [TLS](docs/TLS_TRANSPORT.md) | Encrypted connections: options, server setup, guarantees and errors |
| [Concurrency](docs/CONCURRENCY.md) | What is safe to share between goroutines, how requests on one connection are serialized, and how reconnects interact with them |

## FAQ

### How do I connect to CUBRID with Go?

```go
import (
    "database/sql"
    _ "github.com/cubrid-lab/cubrid-go"
)
db, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
```

### How do I use CUBRID with GORM?

Add the dialector module with `go get github.com/cubrid-lab/cubrid-go/dialector`, then:

```go
import (
    "gorm.io/gorm"
    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
)
db, err := gorm.Open(cubrid.Open("cubrid://dba:@localhost:33000/demodb"), &gorm.Config{})
```

### Does cubrid-go require CGO?

No. cubrid-go is a pure Go implementation that speaks the CUBRID CAS protocol directly over TCP. No shared libraries or CGO needed.

### What Go version is required?

Go 1.21 or later.

### Does cubrid-go support connection pooling?

Yes. See the [Connection Pooling](#connection-pooling) section for a production-oriented example with `PingContext()` and recommended starting values.

### Does cubrid-go support transactions?

Yes. Use `db.Begin()` to start a transaction, then `tx.Commit()` or `tx.Rollback()`.

### Does GORM AutoMigrate work with CUBRID?

Yes. `AutoMigrate` creates tables and adds missing columns. It does not change the type of an existing column: see [AutoMigrate](docs/GORM.md#automigrate).

## Development setup

Use the [development setup guide](docs/DEVELOPMENT_SETUP.md) for the actual language-specific toolchain, clean dependency install, offline tests, **real CUBRID integration readiness** and known setup blockers. The [ADR index](docs/adr/README.md) records proposed release, architecture, TDD and setup decisions. Documentation alone is not a claim that those tests have run or that an unverified runtime/database version is supported.

## Ecosystem

| Package | Description |
|:--------|:------------|
| [cubrid-go](https://github.com/cubrid-lab/cubrid-go) | database/sql driver; GORM dialector in the `dialector` module |

## Roadmap

See [`ROADMAP.md`](ROADMAP.md) for this project's direction and next milestones.


## Disclaimer

This project is part of [CUBRID Lab](https://github.com/cubrid-lab), an independent open-source initiative for CUBRID developer tooling, and is not affiliated with, sponsored by, or endorsed by CUBRID Corporation or the official CUBRID project.

## License

MIT
