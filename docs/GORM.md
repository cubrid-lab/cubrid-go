# GORM Integration Guide

Complete guide for using CUBRID with [GORM](https://gorm.io), Go's most popular ORM.

## Table of Contents

- [Installation](#installation)
  - [Upgrading from v0.3.0 or earlier](#upgrading-from-v030-or-earlier)
- [Quick Start](#quick-start)
- [Connection](#connection)
  - [From DSN String](#from-dsn-string)
  - [From Existing *sql.DB](#from-existing-sqldb)
- [Model Definition](#model-definition)
  - [Basic Model](#basic-model)
  - [Custom Table Name](#custom-table-name)
  - [Column Tags](#column-tags)
  - [CUBRID Type Mapping](#cubrid-type-mapping)
  - [The type tag](#the-type-tag)
- [AutoMigrate](#automigrate)
  - [Columns that differ from the model](#columns-that-differ-from-the-model)
  - [Columns created without their type tag](#columns-created-without-their-type-tag)
- [CRUD Operations](#crud-operations)
  - [Create](#create)
  - [Read](#read)
  - [Update](#update)
  - [Delete](#delete)
- [Transactions](#transactions)
  - [Nested Transactions and Savepoints](#nested-transactions-and-savepoints)
- [Constraint Errors](#constraint-errors)
- [Querying](#querying)
  - [Where Conditions](#where-conditions)
  - [Order, Limit, Offset](#order-limit-offset)
  - [Row Locks](#row-locks)
  - [Joins](#joins)
  - [Raw SQL](#raw-sql)
  - [Aggregations](#aggregations)
  - [Own Clause Builders](#own-clause-builders)
- [Schema Inspection](#schema-inspection)
- [CUBRID-Specific Notes](#cubrid-specific-notes)
- [Complete Example](#complete-example)

---

## Installation

The dialector is the Go module `github.com/cubrid-lab/cubrid-go/dialector`, separate from the driver module `github.com/cubrid-lab/cubrid-go`. It requires the driver and GORM, so one command adds all three:

```bash
go get github.com/cubrid-lab/cubrid-go/dialector
```

The dialector package registers the `cubrid` driver with `database/sql`, so a GORM program does not need a blank import of `github.com/cubrid-lab/cubrid-go`.

The separate module applies from the first release after v0.3.0. Until a `dialector/vX.Y.Z` tag exists, `go get github.com/cubrid-lab/cubrid-go/dialector` resolves to a pseudo-version of `main`. To stay on released code, keep `github.com/cubrid-lab/cubrid-go v0.3.0`, which still contains the package.

### Upgrading from v0.3.0 or earlier

In cubrid-go v0.3.0 and earlier, the `dialector` package was part of the driver module, and the driver module required `gorm.io/gorm`. In later releases, the driver module depends only on the standard library and the dialector has its own module. The import path and the dialector API are unchanged; only `go.mod` changes.

After you upgrade the driver, `go build` reports:

```
no required module provides package github.com/cubrid-lab/cubrid-go/dialector; to add it:
	go get github.com/cubrid-lab/cubrid-go/dialector
```

Run that command, or `go mod tidy`. The dialector module requires a driver release that no longer contains the package, so `go get` also raises the driver to that release if needed.

If you see `ambiguous import: found package github.com/cubrid-lab/cubrid-go/dialector in multiple modules`, your build has the dialector module at a version that requires driver v0.3.0 or earlier, which still contains the package. Run `go get github.com/cubrid-lab/cubrid-go/dialector@latest`; it raises the driver to the release the dialector requires.

Programs that use only `database/sql` need no change; after upgrading, GORM is no longer in their module graph.

---

## Quick Start

```go
package main

import (
    "fmt"
    "log"

    "gorm.io/gorm"
    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
)

type Product struct {
    ID    int     `gorm:"primaryKey;autoIncrement"`
    Name  string  `gorm:"size:100;not null"`
    Price float64 `gorm:"type:DOUBLE;default:0"`
}

func main() {
    db, err := gorm.Open(cubrid.Open("cubrid://dba:@localhost:33000/demodb"), &gorm.Config{})
    if err != nil {
        log.Fatal(err)
    }

    // Create table
    db.AutoMigrate(&Product{})

    // Insert
    db.Create(&Product{Name: "Go Book", Price: 29.99})

    // Query
    var product Product
    db.First(&product, "name = ?", "Go Book")
    fmt.Printf("Found: %s ($%.2f)\n", product.Name, product.Price)
}
```

---

## Connection

### From DSN String

The standard approach — pass a CUBRID DSN to `cubrid.Open()`:

```go
import (
    "gorm.io/gorm"
    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
)

db, err := gorm.Open(cubrid.Open("cubrid://dba:@localhost:33000/demodb"), &gorm.Config{})
```

### From Existing *sql.DB

If you already have a configured `*sql.DB` (e.g., with custom pool settings):

```go
import (
    "database/sql"
    "log"
    "gorm.io/gorm"
    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
    _ "github.com/cubrid-lab/cubrid-go"
)

sqlDB, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
if err != nil {
    log.Fatal(err)
}
sqlDB.SetMaxOpenConns(25)
sqlDB.SetMaxIdleConns(5)

db, err := gorm.Open(cubrid.OpenDB(sqlDB), &gorm.Config{})
```

---

## Model Definition

### Basic Model

Define Go structs with GORM tags to control column types and constraints:

```go
type User struct {
    ID        int       `gorm:"primaryKey;autoIncrement"`
    Username  string    `gorm:"size:50;not null;uniqueIndex"`
    Email     string    `gorm:"size:255;not null"`
    Age       int       `gorm:"type:SMALLINT"`
    Balance   float64   `gorm:"type:DOUBLE;default:0"`
    IsActive  bool      `gorm:"default:true"`     // Stored as SMALLINT (0/1)
    Bio       string    `gorm:"size:1073741823"`  // CUBRID STRING type
    Avatar    []byte    `gorm:"type:BIT VARYING"` // BLOB cannot be read back yet, see below
    CreatedAt time.Time `gorm:"autoCreateTime"`
    UpdatedAt time.Time `gorm:"autoUpdateTime"`
}
```

### Custom Table Name

```go
type User struct {
    // ...
}

func (User) TableName() string {
    return "app_users"
}
```

### Column Tags

| Tag | Effect | CUBRID DDL |
|:----|:-------|:-----------|
| `primaryKey` | Marks as primary key | `PRIMARY KEY` |
| `autoIncrement` | Auto-generated ID | `AUTO_INCREMENT` |
| `size:100` | Sets column size | `VARCHAR(100)` |
| `not null` | Disallow NULL | `NOT NULL` |
| `default:0` | Set default value | `DEFAULT 0` |
| `type:DOUBLE` | Use this SQL type, see [The type tag](#the-type-tag) | `DOUBLE` |
| `uniqueIndex` | Create unique index | `CREATE UNIQUE INDEX` |
| `index` | Create index | `CREATE INDEX` |
| `column:col_name` | Custom column name | Uses `col_name` in DDL |
| `check:age > 0` | None: CUBRID accepts the constraint, but does not store or enforce it. Check the value in your program | `CHECK (age > 0)` in `CREATE TABLE` |

### CUBRID Type Mapping

The dialector maps GORM schema types to CUBRID SQL types:

| GORM DataType | CUBRID SQL Type | Notes |
|:--------------|:----------------|:------|
| `Bool` | `SMALLINT` | 0 = false, 1 = true |
| `Int` (size ≤ 16) | `SMALLINT` | |
| `Int` (size ≤ 32) | `INTEGER` | |
| `Int` (size > 32) | `BIGINT` | |
| `Uint` (size ≤ 8) | `SMALLINT` | |
| `Uint` (size ≤ 16) | `INTEGER` | |
| `Uint` (size ≤ 32) | `BIGINT` | |
| `Uint` (size > 32) | `BIGINT` | |
| `Float` (size ≤ 32) | `FLOAT` | |
| `Float` (size > 32) | `DOUBLE` | |
| `String` (size < 1073741823) | `VARCHAR(n)` | Default size: 256 |
| `String` (size ≥ 1073741823) | `STRING` | CUBRID's unlimited string |
| `Time` | `DATETIME` | Optional precision: `DATETIME(n)` |
| `Bytes` | `BLOB` | |
| `AutoIncrement` (size ≤ 32) | `INTEGER AUTO_INCREMENT` | |
| `AutoIncrement` (size > 32) | `BIGINT AUTO_INCREMENT` | |


> **`[]byte` fields.** The dialector creates `BLOB` columns for them, and the driver cannot read BLOB content yet: `Find` or `First` on such a model returns an error for a non-NULL value ([#115](https://github.com/cubrid-lab/cubrid-go/issues/115)). Until then, declare the field `gorm:"type:BIT VARYING"` if you need to read it back.

### The type tag

The dialector sends the type in a `type:` tag as you write it:

```go
type Event struct {
    ID        int64     `gorm:"type:INTEGER;primaryKey;autoIncrement"` // INTEGER AUTO_INCREMENT
    Price     float64   `gorm:"type:numeric(10,2);default:0"`          // numeric(10,2) DEFAULT 0
    EventDate time.Time `gorm:"type:DATE"`
    Report    string    `gorm:"type:varchar(100000)"`
}
```

- Write the length, precision and scale inside the type. The tags `size`, `precision` and `scale` do not change a tagged type, so `type:numeric;precision:10;scale:2` sends `numeric`, which has no decimal places on CUBRID.
- GORM reads the words `bool`, `int`, `uint`, `float`, `string`, `time` and `bytes`, in upper or lower case, as **its own** type names. They are mapped with the table above: `type:STRING` gives `VARCHAR(256)`, `type:TIME` gives `DATETIME`, and `type:INT` on an `int64` field gives `BIGINT`. For CUBRID's `STRING`, use `size:1073741823`. For `INT`, write `type:INTEGER`. For `TIME`, use a Go type with GORM's `GormDBDataType` method.
- **Only the type belongs in the tag.** For the rest, use GORM's own tags, such as `not null`, `unique` and `default`. A foreign key takes the type from the tag of its key, and leaves out everything from the first word such as `NOT NULL`, `UNIQUE`, `DEFAULT` or `COMMENT` on.
- A Go type that names its type only in GORM's `GormDataType` method, without a tag, becomes `VARCHAR(256)`. Add a tag to choose the type.
- The driver cannot read every CUBRID type yet. See [the type list](../README.md#cubrid--go-results).
- **A foreign key gets the type of the key that it refers to**, because CUBRID refuses two different types there. So you write the tag only at the key. A type tag at the foreign key itself has no effect. This also holds for the columns of a `many2many` table and for a polymorphic ID:

  ```go
  type Customer struct {
      ID     string `gorm:"type:char(36);primaryKey"`
      Orders []Order
  }

  type Order struct {
      ID         int
      CustomerID string // char(36)
  }
  ```

  GORM must know the relation for this. Here only `Customer` names it, so pass both models to the same `AutoMigrate` call.

cubrid-go v0.3.0 and earlier ignore the tag: the column became `VARCHAR(256)`, or the text of the `default` tag was sent as its type. See [Columns created without their type tag](#columns-created-without-their-type-tag).

**Check your tags when you upgrade.** A tag that had no effect before now decides the type of a new table or column:

| Tag | What happens now |
|:----|:-----------------|
| A type that CUBRID does not have, such as `text` or `bigint unsigned` | `CREATE TABLE` or `ADD COLUMN` fails with a syntax error. Use a CUBRID type, or remove the tag |
| `DATE` on a `string` field | The field reads as `2026-01-02T00:00:00Z`, not as the text that you stored. Use `time.Time`, or `varchar(256)` to keep the text |
| `JSON` | The column accepts only valid JSON, where the text column accepted any text |
| `BLOB`, `CLOB`, `SET`, `MULTISET`, `SEQUENCE` | Reading a value returns an error |

---

## AutoMigrate

AutoMigrate creates tables that don't exist and adds missing columns to existing tables:

```go
// Single model
db.AutoMigrate(&User{})

// Multiple models
db.AutoMigrate(&User{}, &Product{}, &Order{})
```

**What AutoMigrate does:**
- Creates tables if they don't exist
- Adds missing columns
- Creates indexes defined in struct tags
- Adds foreign keys that are missing. A second run with the same model does not send them again

**What AutoMigrate does NOT do:**
- Delete columns
- Change the type, the length or the `NOT NULL` of an existing column. If the column is not what the model says, `AutoMigrate` logs a warning and goes on: see [Columns that differ from the model](#columns-that-differ-from-the-model)
- Change the default of an existing column. It does not compare it with the `default` tag either: the driver cannot tell the default of a column
- Add the constraint of a `check:` tag to an existing table. CUBRID does not store it, so it would be sent on each run. `AutoMigrate` logs a warning instead
- Drop tables

To change a default, do it yourself, for example `ALTER TABLE users MODIFY COLUMN active SMALLINT DEFAULT 0`.

> **Note**: Outside a transaction, each statement of `AutoMigrate` commits by itself, so a run that fails midway leaves its earlier changes in place. Inside a transaction, a rollback undoes them: see [Schema Changes in a Transaction](#schema-changes-in-a-transaction).

### Columns that differ from the model

`AutoMigrate` compares an existing column with its field, with or without a `type:` tag. It never changes the column, so the stored data does not change. If the column is not what the model says, it logs a warning on each run and goes on with the next column:

```
cubrid: column "users"."name" is VARCHAR(100), but the model says VARCHAR(200); AutoMigrate does not change it
```

It compares the type, the length, the precision and scale of a `NUMERIC`, and `NOT NULL`. A `string` field without `size:` counts as `VARCHAR(256)`. It cannot compare every type, for example not the elements of a `SET`, and it does not compare the default.

To correct the column, change it yourself as shown in the next section. To keep the column and stop the warning, write in the model what the column is, for example `size:100`, `type:INTEGER` or `not null`. Two cases need more:

- GORM reads some type names, such as `INT` and `FLOAT`, as its own: see [The type tag](#the-type-tag).
- A foreign key gets the type of its key, so write the type in the model of the key. If you migrate only the model with the foreign key, GORM may not know the relation, and the warning can then name `VARCHAR(256)`. Pass both models to the same `AutoMigrate` call.

### Columns created without their type tag

cubrid-go v0.3.0 and earlier ignored the `type:` tag, so a table from such a release can have a `VARCHAR(256)` column where the model says `varchar(100000)` or `numeric(10,2)`. After you upgrade:

- New tables and new columns get the tagged type.
- `AutoMigrate` leaves the existing column alone and logs a warning on each run:

  ```
  cubrid: column "events"."report" is VARCHAR(256), but the model says varchar(100000); AutoMigrate does not change it
  ```

- The program works with the old column as before.

**The same holds when you change a tag later.** After a change from `varchar(100)` to `varchar(1000)`, the column still holds 100 characters.

To correct the column, change it yourself. The statement can fail or change stored values when a value does not fit the new type, for example the text `n/a` in a column that becomes `NUMERIC`. So back up the table and try the statement on a copy first:

```sql
ALTER TABLE events MODIFY COLUMN report VARCHAR(100000);
```

If the column has `NOT NULL` or `DEFAULT`, write them again in the statement: some server versions remove what you leave out, without an error. To remove `NOT NULL`, write `NULL`. To keep the old column instead, write `type:varchar(256)` in the tag.

**Keys need more care.** If the old column is a primary key, a new table that refers to it fails: its foreign key gets the tagged type, such as `char(36)`, but the key is still `VARCHAR(256)`, and CUBRID refuses different types (error -921). `MODIFY COLUMN` may not help, because CUBRID can refuse to change a column that a foreign key uses (error -1045). Write the type that the column **has** in the tag of the key. The new foreign keys then get it too:

| Tag of the key, table from v0.3.0 or earlier | The key column is | Write |
|:-----|:-----|:-----|
| `type:char(36);primaryKey` | `VARCHAR(256)` | `type:varchar(256);primaryKey` |
| `type:INTEGER;primaryKey;autoIncrement` on an `int64` field | `BIGINT` | `type:BIGINT;primaryKey;autoIncrement` |

---

## CRUD Operations

### Create

```go
// Insert a single record
user := User{Username: "alice", Email: "alice@example.com", Age: 28}
result := db.Create(&user)
fmt.Println(user.ID)           // Auto-generated ID is populated
fmt.Println(result.RowsAffected) // 1

// Insert multiple records
users := []User{
    {Username: "bob", Email: "bob@example.com", Age: 32},
    {Username: "carol", Email: "carol@example.com", Age: 25},
}
db.Create(&users)
```

A slice can mix records with and without an ID. The ones without get a generated ID. CUBRID does not move its counter when you give an ID yourself, so a later generated ID can meet it and fail with a duplicate key.

### Read

```go
// Find by primary key
var user User
db.First(&user, 1) // SELECT * FROM users WHERE id = 1

// Find by condition
db.First(&user, "username = ?", "alice")

// Find all
var users []User
db.Find(&users)

// Find with conditions
db.Where("age > ?", 25).Find(&users)

// Select specific columns
db.Select("username", "email").Find(&users)
```

### Update

```go
// Update a single field
db.Model(&user).Update("age", 29)

// Update multiple fields
db.Model(&user).Updates(User{Age: 30, Email: "newalice@example.com"})

// Update with map
db.Model(&user).Updates(map[string]interface{}{
    "age":   30,
    "email": "new@example.com",
})

// Batch update
db.Model(&User{}).Where("age < ?", 20).Update("is_active", false)

// Update at most 100 rows, oldest first
db.Model(&User{}).Where("age < ?", 20).Order("created_at").Limit(100).Update("is_active", false)
```

### Delete

```go
// Delete by primary key
db.Delete(&User{}, 1)

// Delete by condition
db.Where("username = ?", "bob").Delete(&User{})

// Delete with inline condition
db.Delete(&User{}, "age < ?", 18)

// Delete at most 100 rows
db.Where("age < ?", 18).Limit(100).Delete(&User{})
```

`Order` with `Limit` on a delete, and `Offset` on an update or a delete, return an error: see [Limited updates and deletes](#limited-updates-and-deletes).

---

## Transactions

```go
// Automatic transaction (recommended)
err := db.Transaction(func(tx *gorm.DB) error {
    if err := tx.Create(&User{Username: "dave", Email: "dave@example.com"}).Error; err != nil {
        return err // Rollback on error
    }
    if err := tx.Create(&Order{UserID: 1, Total: 59.99}).Error; err != nil {
        return err // Rollback on error
    }
    return nil // Commit
})

// Manual transaction
tx := db.Begin()
if err := tx.Create(&User{Username: "eve"}).Error; err != nil {
    tx.Rollback()
    log.Fatal(err)
}
tx.Commit()
```

Passing `*sql.TxOptions` to a top-level `db.Transaction` or to `db.Begin` honors `Isolation: sql.LevelReadCommitted` and `sql.LevelRepeatableRead` for that transaction; `ReadOnly: true` or any other non-default `Isolation` (including `sql.LevelSerializable`) returns an error (a nested `db.Transaction` uses a savepoint and ignores the options). See [`sql.TxOptions`](API_REFERENCE.md) in the API reference. Without options, transactions run at the session's isolation level.

### Nested Transactions and Savepoints

A `db.Transaction` inside another one uses a savepoint. If the inner function returns an error, only its own work is undone, and the outer transaction can go on:

```go
db.Transaction(func(tx *gorm.DB) error {
    if err := tx.Create(&order).Error; err != nil {
        return err
    }
    // SAVEPOINT sp...; on an error ROLLBACK TO SAVEPOINT sp...
    if err := tx.Transaction(func(nested *gorm.DB) error {
        return nested.Create(&coupon).Error
    }); err != nil {
        log.Print("order saved without the coupon: ", err)
    }
    return nil
})
```

You can also set savepoints yourself, inside a transaction:

```go
tx.SavePoint("before_import")
// ...
tx.RollbackTo("before_import")
```

The name can have letters `A` to `Z`, digits and underscores, and does not start with a digit. Any other name returns an error and is not sent.

**When the context of the nested transaction ends.** The rollback to the savepoint is still sent, and it may go on for up to 30 seconds after the end of the context:

```go
ctx, cancel := context.WithTimeout(ctx, time.Second)
defer cancel()
err := tx.WithContext(ctx).Transaction(func(nested *gorm.DB) error {
    // work that the outer transaction can do without
})
```

- If the context ends between two statements, only the nested work is undone, and the outer transaction can go on.
- If it ends **while a statement runs**, the driver gives up the connection, because it cannot know whether the server ran the statement. Then the whole transaction is lost, also its outer part.

**When the rollback to a savepoint fails**, for example because the connection is lost or no savepoint has this name, the dialector rolls back the whole transaction. Otherwise the outer transaction would commit work that was meant to be undone. GORM does not return the error of the rollback in a nested `db.Transaction`. What you see then:

- The commit of the outer transaction returns an error, and `errors.Is` finds `sql.ErrTxDone` in it (`sql: transaction has already been committed or rolled back`).
- Later statements on the outer transaction return an error too. After `tx.Transaction(...)`, it is the error of the rollback, because GORM keeps that in `tx`. After `tx.WithContext(ctx).Transaction(...)`, it is `sql.ErrTxDone`.
- `tx.RollbackTo` returns an error that contains `the whole transaction is rolled back`. So an explicit `RollbackTo` that the server refuses ends the transaction. After a commit or a rollback, it returns `sql.ErrTxDone`, and after a failed `db.Begin` the error of `Begin`.

**When the rollback of the whole transaction fails too, or gets no answer within 30 seconds**, `tx.RollbackTo` returns an error that contains `the rollback of the whole transaction is not confirmed`. A lost connection is the usual cause. A later commit is still refused (by `database/sql`; a connection pool of your own must do that itself), but it is not known whether the server has undone the work. Without an answer, the connection stays in use until the driver returns, and the server can hold the locks of the transaction. The DSN parameter [`readTimeout`](API_REFERENCE.md#parameters) limits this: the driver then gives up the connection. It is off by default.

In cubrid-go v0.3.0 and earlier, a nested `db.Transaction`, `SavePoint` and `RollbackTo` return `unsupported driver`. `DisableNestedTransaction: true` in `gorm.Config` turns the savepoints off: the inner work then belongs to the outer transaction.

---

## Constraint Errors

Set `TranslateError: true` to get GORM's own errors for a violated key:

```go
db, err := gorm.Open(cubrid.Open(dsn), &gorm.Config{TranslateError: true})

err = db.Create(&User{Email: "alice@example.com"}).Error
if errors.Is(err, gorm.ErrDuplicatedKey) {
    // this email is already there
}
```

| Violation | Error |
|:----------|:------|
| Primary key or unique key | `gorm.ErrDuplicatedKey` |
| Foreign key: the parent row is missing, or a child row still uses the row | `gorm.ErrForeignKeyViolated` |
| Anything else, also `NOT NULL` | the driver's error, unchanged |

The code of the server decides, not its message. The driver's error stays inside the translated one, so `errors.As` with `*cubrid.IntegrityError` or `*cubrid.CubridError` (from `github.com/cubrid-lab/cubrid-go`) still finds it. Without `TranslateError`, you get the driver's error as it is.

---

## Querying

### Where Conditions

```go
// String condition
db.Where("name = ?", "alice").Find(&users)

// Multiple conditions
db.Where("age > ? AND is_active = ?", 25, 1).Find(&users)

// IN
db.Where("nation_code IN ?", []string{"KOR", "USA", "JPN"}).Find(&athletes)

// LIKE
db.Where("name LIKE ?", "%kim%").Find(&users)

// BETWEEN
db.Where("age BETWEEN ? AND ?", 20, 30).Find(&users)

// NOT
db.Not("nation_code = ?", "KOR").Find(&athletes)

// OR
db.Where("nation_code = ?", "KOR").Or("nation_code = ?", "USA").Find(&athletes)
```

### Order, Limit, Offset

```go
// Order
db.Order("created_at DESC").Find(&users)

// Multiple ordering
db.Order("age DESC, name ASC").Find(&users)

// Limit and offset (pagination)
db.Offset(20).Limit(10).Find(&users) // Page 3, 10 per page

// Offset without a limit: all rows after the first 20
db.Order("id").Offset(20).Find(&users)

// Distinct
db.Distinct("nation_code").Find(&athletes)
```

CUBRID has no `OFFSET` without a row count. For `Offset(20)` alone, the dialector sends `LIMIT 9223372036854775787 OFFSET 20`: the largest row count for which the sum is still a `BIGINT`.

### Row Locks

```go
db.Transaction(func(tx *gorm.DB) error {
    var account Account
    // SELECT ... FOR UPDATE
    if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, 1).Error; err != nil {
        return err
    }
    return tx.Model(&account).Update("balance", account.Balance-10).Error
})
```

CUBRID has only `FOR UPDATE` and `FOR UPDATE OF table`. To lock the rows of one table in a join, set `Table: clause.Table{Name: "users"}`, or write the table into the strength: `Strength: "UPDATE OF users"`.

`FOR SHARE`, `NOWAIT`, `SKIP LOCKED` and any other strength return an error that starts with `cubrid: unsupported locking clause`, and the query is not sent. `Row()` has no error to return, so there `Scan` and `Err` of the row return it. In a subquery, such a lock stays in the SQL, so the server refuses the outer query.

### Joins

```go
type OrderWithUser struct {
    OrderID  int
    Total    float64
    Username string
}

var results []OrderWithUser
db.Table("orders").
    Select("orders.id as order_id, orders.total, users.username").
    Joins("JOIN users ON users.id = orders.user_id").
    Where("orders.total > ?", 100).
    Scan(&results)
```

### Raw SQL

```go
// Raw query
var users []User
db.Raw("SELECT * FROM users WHERE age > ?", 25).Scan(&users)

// Raw exec
db.Exec("UPDATE products SET price = price * 1.1 WHERE category = ?", "electronics")
```

Give each call one statement. With arguments, or with `PrepareStmt: true`, a text with several statements returns an error and nothing runs; see [Several statements with arguments](API_REFERENCE.md#several-statements-with-arguments). One form panics instead: with `PrepareStmt: true`, GORM drops the error of a failed prepare in `db.Raw(...).Row()` and returns an empty row, so its `Scan` panics. `Rows()` and `Scan(&dest)` return the error.

### Aggregations

```go
// Count
var count int64
db.Model(&User{}).Where("is_active = ?", 1).Count(&count)

// Sum, Avg, Min, Max — use Raw SQL
var avgAge float64
db.Raw("SELECT AVG(age) FROM users WHERE is_active = 1").Scan(&avgAge)

// Group By
type NationCount struct {
    NationCode string
    Total      int
}
var stats []NationCount
db.Model(&Athlete{}).
    Select("nation_code, COUNT(*) as total").
    Group("nation_code").
    Having("COUNT(*) > ?", 10).
    Scan(&stats)
```

### Own Clause Builders

The dialector renders the `LIMIT`, `FOR`, `ON CONFLICT` and `INSERT` clauses itself. A builder that you set for one of them in `gorm.Config.ClauseBuilders` is used instead. Then the rules in this guide for that clause no longer apply.

---

## Schema Inspection

The CUBRID GORM migrator provides schema introspection methods. They read CUBRID's catalog views, and compare names without regard to upper and lower case, as CUBRID does.

**Owners.** Since CUBRID 11.2, two users can have tables of the same name. A name without an owner then means a table of the user that is connected. For a table of another user, write the owner in front: `HasTable("app.items")`, `db.Table("app.items")`, or a model whose `TableName` returns `app.items`. Before 11.2, a name belongs to one table, so the lookups ignore the owner.

**What changed after v0.3.0.** Check these before you upgrade a program that runs `AutoMigrate`:

- On 11.2 and later, `HasTable("t")` no longer finds a table `t` of another user, and `AutoMigrate` then creates one for the connected user. Write `owner.t` if you mean the other table.
- Synonyms are not looked up. If a model uses a synonym as its table name, `AutoMigrate` now tries to create a table with that name, and the server refuses it. Return `owner.table` from `TableName` instead.
- A name with a dot is quoted as an owner and a table: `"app"."items"`. It used to be sent as one name, `"app.items"`, also on 10.2 and 11.0. A table whose own name has a dot can no longer be reached this way.

**Failed lookups.** These methods return only `true` or `false`. If the query fails, for example because the connection is lost, they return `false` and log an error that starts with `cubrid: HasTable failed` (or the name of the other method). `AutoMigrate` then tries to create an object that may be there already. The server refuses that, and `AutoMigrate` returns the error.

### HasTable

```go
migrator := db.Migrator()

if migrator.HasTable(&User{}) {
    fmt.Println("users table exists")
}

// Or by string name
if migrator.HasTable("products") {
    fmt.Println("products table exists")
}
```

> **Implementation**: Queries `db_class`. A view counts as a table here

### HasColumn

```go
if migrator.HasColumn(&User{}, "email") {
    fmt.Println("email column exists")
}
```

The name of the field in the model, such as `"Email"`, works too.

> **Implementation**: Queries `db_attribute`

### HasIndex

```go
if migrator.HasIndex(&User{}, "idx_users_email") {
    fmt.Println("index exists")
}
```

> **Implementation**: Queries `db_index`

### HasConstraint

```go
if migrator.HasConstraint(&Order{}, "fk_orders_user") {
    fmt.Println("foreign key exists")
}
```

It finds foreign keys and unique constraints. A `check:` constraint is never found: CUBRID accepts it, but does not store it. For the same reason, `CreateConstraint` sends nothing for it and logs a warning.

> **Implementation**: Queries `db_index`, where CUBRID keeps an index with the name of the constraint

### GetTables

```go
tables, err := migrator.GetTables()
```

It returns the names of the tables of the connected user, in lower case. Views, system tables and the tables of other users are left out.

> **Implementation**: Queries `db_class`

### CurrentDatabase

```go
name := migrator.CurrentDatabase()
fmt.Println("Current database:", name)
```

> **Implementation**: Executes `SELECT DATABASE()`

---

## CUBRID-Specific Notes

### No BOOLEAN Type

CUBRID (older versions) has no native `BOOLEAN` type. The dialector maps Go `bool` to `SMALLINT`:

```go
type Setting struct {
    ID      int  `gorm:"primaryKey;autoIncrement"`
    Enabled bool `gorm:"default:true"` // Stored as SMALLINT: 0 or 1
}

// When querying, use 0/1 instead of true/false in raw SQL:
db.Where("enabled = ?", 1).Find(&settings)
```

### Upserts

`clause.OnConflict` becomes CUBRID's `INSERT ... ON DUPLICATE KEY UPDATE`. A form that CUBRID cannot run returns an error that starts with `cubrid: unsupported ON CONFLICT`, and the statement is not sent.

```go
// Insert the user, or update the name of the row that already has this key.
db.Clauses(clause.OnConflict{
    DoUpdates: clause.AssignmentColumns([]string{"name"}),
}).Create(&user)
// INSERT INTO "users" ("email","name") VALUES (?,?) ON DUPLICATE KEY UPDATE "name"=?
```

- **Any unique key counts.** CUBRID updates the row that has the same value in the primary key **or in any other unique key**. So only the primary key is accepted as a target in `Columns`. Another target, `OnConstraint`, `Where` and `TargetWhere` return an error. Leave `Columns` out if a clash on any unique key may update the row.
- `DoNothing: true` sets the primary key to itself, so the existing row does not change.
- `excluded.column` inside `gorm.Expr` returns an error: CUBRID has no way to name the row being inserted. `AssignmentColumns`, `Assignments` and `UpdateAll` work, because the dialector sends the value a second time.
- **Structs are sent one row per statement**, so the rows of a slice can have different values, and a slice costs one round trip per row. GORM's SQL log shows only the last of these statements, with the row count of all of them.
- **A failing row can leave the rows before it written.** Only GORM's default transaction undoes them. GORM starts none with `SkipDefaultTransaction`, nor inside `db.Transaction` or after `db.Begin`. There, return the error from the `db.Transaction` function, or call `Rollback`. If your code handles the error and commits, the earlier rows stay.
- Maps, and `DryRun` or `ToSQL`, still use one statement. There, a column to update must have the same value in every row, or the call returns an error.
- A generated ID is not filled in for a duplicate: the field stays zero.
- For structs, `RowsAffected` counts 1 for an inserted row, 2 for an updated one and 0 for a duplicate with `DoNothing`. After an error it can include rows that a rollback has undone. For maps it is the number that the server returns, which is 2 for a duplicate with `DoNothing` too, so do not use it there to tell whether a row was inserted.

GORM adds `OnConflict` by itself in two places, so these rules apply there too:

- `Save` with a slice, or with a primary key when its `UPDATE` matched no row. See [`Save` and rows that the `UPDATE` does not match](#save-and-rows-that-the-update-does-not-match).
- Saving associations. A related record that is already there is left as it is, or gets the new foreign key. See [Related records that are already there](#related-records-that-are-already-there).

#### `Save` and rows that the `UPDATE` does not match

`Save` of a struct with a primary key sends an `UPDATE`. If that matched 0 rows, **for any reason**, GORM sends the row again as an upsert that updates all columns. The upsert does not repeat your conditions. GORM does this with other databases too. So:

| Why the `UPDATE` matched no row | What the upsert does |
|:-----|:-------|
| No row has this primary key | inserts the row; if it clashes with another unique key, it updates **that other row** |
| `Where("version = ?", 1).Save(&row)`, and someone else has raised the version | overwrites the row of the other writer, without an error |
| The row is soft-deleted | overwrites it, and restores it, because `deleted_at` becomes `NULL` |

To write only if the condition holds, use `Updates` and check the count:

```go
tx := db.Model(&row).Where("version = ?", 1).Select("*").Updates(&row)
if tx.Error == nil && tx.RowsAffected == 0 {
    // the row is gone, soft-deleted or has another version
}
```

#### Related records that are already there

If a new record clashes on a unique key while its own primary key is zero, the dialector does not know the primary key of the existing row. When GORM needs that key as the foreign key of another row, the call returns an error, because the foreign key would be 0:

```go
// "kr" is already in countries, where code is unique.
db.Create(&City{Name: "Seoul", Country: &Country{Code: "kr"}}) // error, no city is inserted

var country Country
if err := db.Where("code = ?", "kr").First(&country).Error; err != nil {
    return err
}
db.Create(&City{Name: "Seoul", Country: &country})
```

- The same holds for `many2many` records, and for the children of a record that you upsert yourself. Rows that were written before the error stay unless the transaction is rolled back, as described above.
- There is no error when no foreign key needs the unknown value: for example for a has-many child, which gets the foreign key of its parent, or for a foreign key that refers to a column other than the primary key.
- A record that has a primary key of its own, but clashes with another row on a different unique key, is **not** detected. The foreign key then has the primary key that you gave, and no row may have it. Load such records before you link them too.

### Limited updates and deletes

`Limit` and `Order` apply to `UPDATE`, and so to a soft delete. CUBRID has no `DELETE ... ORDER BY`, and no `OFFSET` in either statement. A call that needs one of them returns an error and changes nothing; the check runs before any `BeforeUpdate` or `BeforeDelete` hook.

| Call | Result |
|:-----|:-------|
| `Limit(n).Update(...)`, `Order(...).Limit(n).Update(...)` | at most `n` rows change, in that order |
| `Limit(n).Delete(...)` | at most `n` rows are deleted; the server picks them |
| `Order(...).Limit(n).Delete(...)` | error, except for a soft delete |
| `Order(...).Delete(...)` without a limit | every matching row is deleted; the order is left out |
| `Limit(n)` on a delete that also selects associations | error, because GORM would delete the associations of every given row |
| `Offset(n)` on an update or a delete | error |

To delete the first rows in an order, select their keys first:

```go
var ids []int
db.Model(&User{}).Where("age < ?", 18).Order("id").Limit(10).Pluck("id", &ids)
db.Delete(&User{}, ids)
```

`db.First(&user).Delete(&user)` in one chain returns the same error, because the delete inherits the `ORDER BY` and `LIMIT 1` of `First` or `Last`. Call `db.Delete(&user)` separately, or use `Take`, which adds no order.

An update with `Limit` still saves the associations of every model in the slice that you pass, also of rows that the limit leaves out. Add `Omit(clause.Associations)` when the slice can hold more models than the limit.

### Schema Changes in a Transaction

CUBRID runs DDL inside the current transaction and does not commit it by itself. If the transaction rolls back, the schema changes are undone, together with the rows written before them:

```go
err := db.Transaction(func(tx *gorm.DB) error {
    if err := tx.AutoMigrate(&NewTable{}); err != nil {
        return err
    }
    return tx.Create(&NewTable{Name: "first"}).Error // an error also removes the new table
})
```

This was tested on CUBRID 11.4 for a new table, an added column, `DROP INDEX` and `DROP TABLE`. Try other schema changes on a copy of your data first.

### Identifier Quoting

The dialector uses double-quotes (`"`) for identifier quoting:

```go
// Generates: SELECT "name", "email" FROM "users"
db.Select("name", "email").Find(&users)
```

### AUTO_INCREMENT Handling

The dialector handles AUTO_INCREMENT specially:

1. `DataTypeOf()` appends `AUTO_INCREMENT` directly to the type: `INTEGER AUTO_INCREMENT`
2. `DefaultValueOf()` returns `NULL` for auto-increment fields, because CUBRID then generates the key. It is used only for a slice in which some records have an ID
3. `FullDataTypeOf()` strips any trailing ` DEFAULT ` that GORM's base migrator may add

So the DDL looks like this:
```sql
CREATE TABLE users (
    "id" INTEGER AUTO_INCREMENT,
    ...
)
```

---

## Complete Example

A full working example demonstrating models, migrations, CRUD, transactions, and queries:

```go
package main

import (
    "fmt"
    "log"
    "time"

    "gorm.io/gorm"
    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
)

// ─── Models ─────────────────────────────────────────

type Author struct {
    ID        int       `gorm:"primaryKey;autoIncrement"`
    Name      string    `gorm:"size:100;not null"`
    Email     string    `gorm:"size:255;uniqueIndex"`
    CreatedAt time.Time `gorm:"autoCreateTime"`
}

type Book struct {
    ID          int     `gorm:"primaryKey;autoIncrement"`
    Title       string  `gorm:"size:200;not null"`
    AuthorID    int     `gorm:"not null;index"`
    Price       float64 `gorm:"type:DOUBLE;default:0"`
    PublishYear int     `gorm:"type:INTEGER"`
    InStock     bool    `gorm:"default:true"`
}

func main() {
    // Connect
    dsn := "cubrid://dba:@localhost:33000/demodb"
    db, err := gorm.Open(cubrid.Open(dsn), &gorm.Config{})
    if err != nil {
        log.Fatal("connection failed:", err)
    }

    // Migrate
    if err := db.AutoMigrate(&Author{}, &Book{}); err != nil {
        log.Fatal("migration failed:", err)
    }
    fmt.Println("Tables created successfully")

    // Create author + books in a transaction
    err = db.Transaction(func(tx *gorm.DB) error {
        author := Author{Name: "Brian Kernighan", Email: "bwk@example.com"}
        if err := tx.Create(&author).Error; err != nil {
            return err
        }

        books := []Book{
            {Title: "The C Programming Language", AuthorID: author.ID, Price: 49.99, PublishYear: 1978},
            {Title: "The Practice of Programming", AuthorID: author.ID, Price: 39.99, PublishYear: 1999},
            {Title: "The Go Programming Language", AuthorID: author.ID, Price: 44.99, PublishYear: 2015},
        }
        if err := tx.Create(&books).Error; err != nil {
            return err
        }

        fmt.Printf("Created author (ID=%d) with %d books\n", author.ID, len(books))
        return nil
    })
    if err != nil {
        log.Fatal("transaction failed:", err)
    }

    // Query: find books by author
    var books []Book
    db.Where("author_id = ?", 1).Order("publish_year ASC").Find(&books)
    for _, b := range books {
        fmt.Printf("  %d: %s ($%.2f)\n", b.PublishYear, b.Title, b.Price)
    }

    // Aggregate: average price
    var avgPrice float64
    db.Raw("SELECT AVG(price) FROM book").Scan(&avgPrice)
    fmt.Printf("Average book price: $%.2f\n", avgPrice)

    // Update price
    db.Model(&Book{}).Where("publish_year < ?", 2000).Update("price", 19.99)

    // Count
    var count int64
    db.Model(&Book{}).Where("in_stock = ?", 1).Count(&count)
    fmt.Printf("Books in stock: %d\n", count)

    // Cleanup
    db.Exec("DROP TABLE IF EXISTS book")
    db.Exec("DROP TABLE IF EXISTS author")
}
```

**Expected output**:
```
Tables created successfully
Created author (ID=1) with 3 books
  1978: The C Programming Language ($49.99)
  1999: The Practice of Programming ($39.99)
  2015: The Go Programming Language ($44.99)
Average book price: $44.99
Books in stock: 3
```
