# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.4.0](https://github.com/cubrid-lab/cubrid-go/compare/v0.3.0...v0.4.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* refuse a text with several statements where only the first would run ([#212](https://github.com/cubrid-lab/cubrid-go/issues/212))
* do not hand a session with an open transaction to the next caller of the pool ([#204](https://github.com/cubrid-lab/cubrid-go/issues/204))
* find foreign keys, owners and failed lookups in the GORM migrator ([#195](https://github.com/cubrid-lab/cubrid-go/issues/195))
* send the type tag of a GORM field instead of ignoring it ([#192](https://github.com/cubrid-lab/cubrid-go/issues/192))
* apply Limit, Order and OnConflict to GORM writes instead of dropping them ([#190](https://github.com/cubrid-lab/cubrid-go/issues/190))
* report a zero date as an error instead of a wrong date ([#177](https://github.com/cubrid-lab/cubrid-go/issues/177))
* fail on BLOB and CLOB reads instead of returning the locator ([#170](https://github.com/cubrid-lab/cubrid-go/issues/170))
* move the GORM dialector into its own nested module ([#147](https://github.com/cubrid-lab/cubrid-go/issues/147))

### Features

* add Config and Connector, and report an invalid DSN from sql.Open ([#182](https://github.com/cubrid-lab/cubrid-go/issues/182)) ([2647515](https://github.com/cubrid-lab/cubrid-go/commit/264751500ad13e0b86b75a078c1417471c2818be))
* add opt-in TLS with certificate verification ([#184](https://github.com/cubrid-lab/cubrid-go/issues/184)) ([c0e3ce9](https://github.com/cubrid-lab/cubrid-go/commit/c0e3ce9040052cbffc646cd6a9b3d01ee78adb27))
* add savepoints and error translation to the GORM dialector ([#194](https://github.com/cubrid-lab/cubrid-go/issues/194)) ([fb07e36](https://github.com/cubrid-lab/cubrid-go/commit/fb07e364c69085f7a05945e4b83b80f0dfaf9119))
* bind the arguments of direct queries instead of interpolating them ([#157](https://github.com/cubrid-lab/cubrid-go/issues/157)) ([40e8bb4](https://github.com/cubrid-lab/cubrid-go/commit/40e8bb42c92cd12ad09322f12e05f4b7d143ca6e))
* classify server errors by indicator and code, and let errors.As reach *CubridError ([#153](https://github.com/cubrid-lab/cubrid-go/issues/153)) ([d2c4b2d](https://github.com/cubrid-lab/cubrid-go/commit/d2c4b2d99376484ac89928b787a32ee8ecf85f00))
* honor read committed and repeatable read in BeginTx ([#132](https://github.com/cubrid-lab/cubrid-go/issues/132)) ([1e58de8](https://github.com/cubrid-lab/cubrid-go/commit/1e58de8e94bc78d9165003d7d0ab9f54140e9126))
* report column length, decimal size, nullability and scan type ([#174](https://github.com/cubrid-lab/cubrid-go/issues/174)) ([bb19750](https://github.com/cubrid-lab/cubrid-go/commit/bb197503ef9a180a84818487a912e9b349570911))


### Bug Fixes

* apply Limit, Order and OnConflict to GORM writes instead of dropping them ([#190](https://github.com/cubrid-lab/cubrid-go/issues/190)) ([b5399cd](https://github.com/cubrid-lab/cubrid-go/commit/b5399cd530cd90b1f46c0525d68b1187cf758c1f))
* bound row fetches by the query context, and fetches, Commit and Rollback by a DSN readTimeout ([#156](https://github.com/cubrid-lab/cubrid-go/issues/156)) ([a335421](https://github.com/cubrid-lab/cubrid-go/commit/a335421b893bd700c82fcaabd497fa538929d092))
* commit a query with several statements when its rows are done ([#186](https://github.com/cubrid-lab/cubrid-go/issues/186)) ([1ea858f](https://github.com/cubrid-lab/cubrid-go/commit/1ea858fe88e3e1dcb7bf860108d884dfcd7833c5))
* commit CALL with autocommit on and return its value ([#181](https://github.com/cubrid-lab/cubrid-go/issues/181)) ([f55f302](https://github.com/cubrid-lab/cubrid-go/commit/f55f302cd607187b60b0feb19ed7fd525ee21e00))
* create a slice in which only some records have an ID ([#196](https://github.com/cubrid-lab/cubrid-go/issues/196)) ([dd9db74](https://github.com/cubrid-lab/cubrid-go/commit/dd9db74eec923c7bb153f506f7cfb2028581399e))
* decode TIMESTAMPTZ, TIMESTAMPLTZ, DATETIMETZ and DATETIMELTZ values ([#169](https://github.com/cubrid-lab/cubrid-go/issues/169)) ([955695a](https://github.com/cubrid-lab/cubrid-go/commit/955695a15d01d7c72fee09f9dccd8fce8893eb1a))
* do not block a pinned connection on a stale statement with open rows ([#171](https://github.com/cubrid-lab/cubrid-go/issues/171)) ([79c220c](https://github.com/cubrid-lab/cubrid-go/commit/79c220cadc88e515b80d296628404ab0ca23ce72))
* do not hand a session with an open transaction to the next caller of the pool ([#204](https://github.com/cubrid-lab/cubrid-go/issues/204)) ([c669cd5](https://github.com/cubrid-lab/cubrid-go/commit/c669cd5b187e961ba250d5a19562be517725b443))
* fail on BLOB and CLOB reads instead of returning the locator ([#170](https://github.com/cubrid-lab/cubrid-go/issues/170)) ([9ece444](https://github.com/cubrid-lab/cubrid-go/commit/9ece4448a5b9f6917d7e1d2001cabe1ed5fef7a3))
* find foreign keys, owners and failed lookups in the GORM migrator ([#195](https://github.com/cubrid-lab/cubrid-go/issues/195)) ([d7d861f](https://github.com/cubrid-lab/cubrid-go/commit/d7d861f61e280daa20a16c5fd787ff5e7948b3bf))
* ignore ? inside quoted identifiers in InterpolateArgs ([#206](https://github.com/cubrid-lab/cubrid-go/issues/206)) ([8bc4215](https://github.com/cubrid-lab/cubrid-go/commit/8bc42158f14bfa0f7cd211dbd5bf7b394d16526f))
* keep the collection kind of SET, MULTISET and SEQUENCE columns ([#152](https://github.com/cubrid-lab/cubrid-go/issues/152)) ([1ea5b29](https://github.com/cubrid-lab/cubrid-go/commit/1ea5b29aaa0fec8d6bf4476e8ae56197b3de6fa5))
* keep the DSN password out of DSN parse errors ([#139](https://github.com/cubrid-lab/cubrid-go/issues/139)) ([99610b9](https://github.com/cubrid-lab/cubrid-go/commit/99610b98a990c9e44734ea4e8f97780dce346529))
* read each row cell at exactly its declared size ([#150](https://github.com/cubrid-lab/cubrid-go/issues/150)) ([adf645c](https://github.com/cubrid-lab/cubrid-go/commit/adf645c6b22ea339825b37c23fe9cdfb27b46c1a))
* refuse a text with several statements where only the first would run ([#212](https://github.com/cubrid-lab/cubrid-go/issues/212)) ([8703614](https://github.com/cubrid-lab/cubrid-go/commit/87036146ce5ba582eeb1e051ae4c77e1990a49e5))
* reject a negative timeout or readTimeout in the DSN ([#167](https://github.com/cubrid-lab/cubrid-go/issues/167)) ([b51028f](https://github.com/cubrid-lab/cubrid-go/commit/b51028f39ab02d5d3cc3c587ef654afd090ec43b))
* reject DSN ports outside the valid TCP range ([#123](https://github.com/cubrid-lab/cubrid-go/issues/123)) ([b296203](https://github.com/cubrid-lab/cubrid-go/commit/b2962034f7cca2a8eb17c39f67781583eaee99df))
* reject malformed DSN query options before applying defaults ([#208](https://github.com/cubrid-lab/cubrid-go/issues/208)) ([1b4223a](https://github.com/cubrid-lab/cubrid-go/commit/1b4223a7b2deffd8d1a6efc8fdfd474eea9c8b85))
* reject nonexistent DST gap times in zoned decoding ([#207](https://github.com/cubrid-lab/cubrid-go/issues/207)) ([df758ca](https://github.com/cubrid-lab/cubrid-go/commit/df758ca2812d9b9e42aa88537ff9f266ffb46108))
* report a zero date as an error instead of a wrong date ([#177](https://github.com/cubrid-lab/cubrid-go/issues/177)) ([40e3a49](https://github.com/cubrid-lab/cubrid-go/commit/40e3a49cd1faeea0712502795b4b9f196edd7036))
* restore the DSN autocommit mode when a transaction ends ([#131](https://github.com/cubrid-lab/cubrid-go/issues/131)) ([a4fe1ab](https://github.com/cubrid-lab/cubrid-go/commit/a4fe1ab2da755ec5f976d9160c9839a259215f5d))
* return context.DeadlineExceeded when the socket times out first ([#223](https://github.com/cubrid-lab/cubrid-go/issues/223)) ([89e2e43](https://github.com/cubrid-lab/cubrid-go/commit/89e2e43af286ecdedf80ea8c8dc51cefc9aa28ab))
* return the first result of a multi-statement query instead of no rows ([#168](https://github.com/cubrid-lab/cubrid-go/issues/168)) ([18e79ca](https://github.com/cubrid-lab/cubrid-go/commit/18e79cadebe88e60778738a8a194566072856953))
* return the generated key of the INSERT itself from LastInsertId ([#185](https://github.com/cubrid-lab/cubrid-go/issues/185)) ([f646b7c](https://github.com/cubrid-lab/cubrid-go/commit/f646b7c5a6f1e757aaa031e1fd88d7c543e97511))
* reuse the prepared handle and bind values for prepared statements ([#154](https://github.com/cubrid-lab/cubrid-go/issues/154)) ([ae449aa](https://github.com/cubrid-lab/cubrid-go/commit/ae449aaef13fe884c3e41acd58e11af4b560effe))
* send GORM offsets and row locks in a form that CUBRID accepts ([#193](https://github.com/cubrid-lab/cubrid-go/issues/193)) ([319e6ee](https://github.com/cubrid-lab/cubrid-go/commit/319e6eec72f9ff40c5c09ddd1237e5a7fd0a9ce5))
* send the type tag of a GORM field instead of ignoring it ([#192](https://github.com/cubrid-lab/cubrid-go/issues/192)) ([289ab8b](https://github.com/cubrid-lab/cubrid-go/commit/289ab8bcf83da176337a390248f4c8f47e079f18))
* skip question marks in double-quoted names in InterpolateArgs ([#222](https://github.com/cubrid-lab/cubrid-go/issues/222)) ([7a0e574](https://github.com/cubrid-lab/cubrid-go/commit/7a0e574cc8303fcc61cee8d05c5d475be638f629))
* stop repeated DDL for default and check tags in AutoMigrate, and list tables in the GORM dialector ([#203](https://github.com/cubrid-lab/cubrid-go/issues/203)) ([d4954c1](https://github.com/cubrid-lab/cubrid-go/commit/d4954c173787cf419e240dc83b656f7a0a332e66))
* validate sizes and counts in CAS replies before allocating or slicing ([#103](https://github.com/cubrid-lab/cubrid-go/issues/103)) ([d5c9c9f](https://github.com/cubrid-lab/cubrid-go/commit/d5c9c9fb0fff0a08c5ae76c9dcf102b00e670bf7))
* warn about a changed column instead of failing in AutoMigrate ([#259](https://github.com/cubrid-lab/cubrid-go/issues/259)) ([5170b55](https://github.com/cubrid-lab/cubrid-go/commit/5170b5546e3dc98831ad25243c482239a619e0ce))


### Code Refactoring

* move the GORM dialector into its own nested module ([#147](https://github.com/cubrid-lab/cubrid-go/issues/147)) ([cee771f](https://github.com/cubrid-lab/cubrid-go/commit/cee771f47b31256be74b28e2931294f98ca5c348))

## [0.3.0](https://github.com/cubrid-lab/cubrid-go/compare/v0.2.1...v0.3.0) (2026-12-09)

The curated release note is [docs/releases/v0.3.0.md](docs/releases/v0.3.0.md).

### Upgrade notes

- **Module path moved to `github.com/cubrid-lab/cubrid-go`.** The repository
  lives under the `cubrid-lab` organization, and starting with v0.3.0 the Go
  module path is `github.com/cubrid-lab/cubrid-go` (GORM dialector:
  `github.com/cubrid-lab/cubrid-go/dialector`). Releases up to and including
  v0.2.1 keep their published path, `github.com/cubrid-labs/cubrid-go`, and
  stay fetchable under it through the module proxy and the GitHub redirect.
  v0.3.0 and later exist only under the new path: requesting one through the
  old path fails with a "module declares its path as
  github.com/cubrid-lab/cubrid-go" error. To migrate:

  ```sh
  go get github.com/cubrid-lab/cubrid-go@v0.3.0
  grep -rl --null 'github.com/cubrid-labs/cubrid-go' --include='*.go' . \
    | xargs -0 -r sed -i 's#github.com/cubrid-labs/cubrid-go#github.com/cubrid-lab/cubrid-go#g'
  go mod tidy
  grep -rn 'cubrid-labs/cubrid-go' --include='*.go' --include=go.mod .
  ```

  `go mod tidy` drops the old `github.com/cubrid-labs/cubrid-go` requirement
  once no file imports it. On macOS use `sed -i ''`. Update any `replace`
  directive for the old path by hand, and run `go mod vendor` again if you
  vendor dependencies. The last command must print nothing. Do not import both paths in one
  program: each path registers the `cubrid` driver name, and `database/sql`
  panics on the second registration.
- **Malformed DSN options are now errors.** A nonempty `autocommit` or
  `timeout` value that does not parse returns `cubrid: invalid autocommit` or
  `cubrid: invalid timeout` from the first connection instead of silently
  using the default.
- **Some parameters are now rejected.** NaN and infinite `float64` parameters
  return a `*ProgrammingError`; `string` parameters containing NUL (`0x00`) or
  Ctrl-Z (`0x1A`) are rejected (use `[]byte` for binary data). `FormatValue`
  and `InterpolateArgs` apply the same rules.
- **Backslashes are stored as written.** On the default
  `no_backslash_escapes=yes`, v0.2.1 and earlier doubled each backslash in a
  `string` parameter; v0.3.0 stores it unchanged, and `FormatValue` and
  `InterpolateArgs` no longer double backslashes. Rows written that way are
  not repaired.
- **Transaction options keep failing, with a new error prefix.** As in
  v0.2.1, `db.BeginTx` with `ReadOnly: true` or an isolation level other than
  `sql.LevelDefault` returns an error and starts no transaction; isolation
  levels are not supported yet
  ([#106](https://github.com/cubrid-lab/cubrid-go/issues/106)). The driver
  now returns these errors itself, so their text starts with `cubrid:` instead
  of `sql:` (`cubrid: driver does not support read-only transactions`,
  `cubrid: driver does not support non-default isolation level`). Matching on
  `driver does not support` works with both versions.
- **Network errors during a request are now `*OperationalError`.** If the
  connection breaks after any part of a request was sent, the call returns an
  `*OperationalError` that does not wrap the network error, and the connection
  is closed, because the statement may already have run. A request canceled or
  timed out after it was sent returns the context's error with the same
  uncertainty. Only a request of which nothing was sent returns
  `driver.ErrBadConn`, which `database/sql` retries; a lost `db.Ping` reply
  returns an error that matches `driver.ErrBadConn` (`errors.Is`).
- **Dependencies and round trips.** The minimum Go version is still 1.21. The
  module now requires `gorm.io/gorm` v1.31.2 (was v1.31.1). After an
  autocommitted statement the next request first sends a small `CHECK_CAS`
  probe, and each new physical connection runs `SELECT CHAR_LENGTH('\\')`
  once before its first query with parameters.

### ⚠ BREAKING CHANGES

* move the Go module to github.com/cubrid-lab/cubrid-go ([#82](https://github.com/cubrid-lab/cubrid-go/issues/82)) ([70061ec](https://github.com/cubrid-lab/cubrid-go/commit/70061ec84d64fb4f4800523d427a1cfae37e8b0a))
* behavior changes for DSN options, rejected parameters, backslashes,
  transaction option errors and network errors: see Upgrade notes above

### Features

* **Context support.** `QueryContext` and `ExecContext` honor cancellation and
  deadlines, and `BeginTx` checks the context
  ([b43a5a6](https://github.com/cubrid-lab/cubrid-go/commit/b43a5a60e01e6a429259c392c8d9ca7d0103250d)).
  `BeginTx` rejects `ReadOnly` and non-default isolation levels before
  sending anything, as `database/sql` did for v0.2.1 (see Upgrade notes)
  ([#136](https://github.com/cubrid-lab/cubrid-go/issues/136)).
  `PrepareContext` and a prepared statement's `ExecContext`/`QueryContext`
  honor the context too. A reply that has arrived wins over a later
  cancellation; if the cancellation interrupts only the `LAST_INSERT_ID()`
  lookup, `Exec` succeeds and `Result.LastInsertId` returns the error
  ([#99](https://github.com/cubrid-lab/cubrid-go/issues/99)).
  Canceling a request during the `CHECK_CAS` probe or a reconnect returns
  `context.Canceled` promptly, also with `timeout=0`, and a late cancel does
  not affect the next request on the connection
  ([#85](https://github.com/cubrid-lab/cubrid-go/issues/85)).
  `Rows.Next`, `Commit` and `Rollback` still take no context.
* **`db.Ping` reaches the server.** The connection implements `driver.Pinger`
  and `driver.Validator`: `db.PingContext` sends `GET_DB_VERSION` on a pooled
  connection, honors the context, and reports a dead connection as
  `driver.ErrBadConn` so the pool discards it
  ([#94](https://github.com/cubrid-lab/cubrid-go/issues/94)).

### Bug Fixes

* **`no_backslash_escapes` data corruption.** String parameters were always
  escaped MySQL-style (`\` → `\\`), which corrupts data on CUBRID's default
  `no_backslash_escapes=yes`. The driver now detects the server's escaping mode
  once per physical connection (probing with `SELECT CHAR_LENGTH('\\')`) and
  escapes string literals accordingly. If the mode cannot be determined,
  execution fails instead of guessing
  ([#28](https://github.com/cubrid-lab/cubrid-go/issues/28)).
* **Reconnect after the broker releases the CAS.** Under
  `KEEP_CONNECTION=AUTO` the broker can release the CAS between requests; the
  next request then failed on a dead socket. The driver now reconnects
  ([#12](https://github.com/cubrid-lab/cubrid-go/issues/12)). It first checks
  the CAS with `CHECK_CAS` (FC=32) on the same socket and reconnects only when
  that check fails, as the official JDBC driver does, so session state such as
  `LAST_INSERT_ID()` is kept between autocommitted statements. The check is
  bounded by the `timeout` DSN option and the request deadline
  ([#38](https://github.com/cubrid-lab/cubrid-go/issues/38)). After a
  reconnect the driver never sends a statement or result-set handle from the
  earlier session, where the same handle number could belong to another
  statement: such a statement returns `driver.ErrBadConn` before anything is
  sent, so `database/sql` prepares it again, and fetching from such a result
  set returns an `*OperationalError`
  ([#42](https://github.com/cubrid-lab/cubrid-go/issues/42)).
* **A connection that breaks mid-request is closed.** A lost reply or a
  partially sent request returns a non-retriable `*OperationalError` and
  retires the physical session instead of leaving it in the pool, because the
  statement may already have run; only a request of which nothing was sent
  returns `driver.ErrBadConn` and is retried (see Upgrade notes)
  ([#65](https://github.com/cubrid-lab/cubrid-go/issues/65)).
* **Rows hold the connection lock; failed `Open` closes the socket.**
  `Rows.Next` and `Rows.Close` now hold the connection's mutex while they
  fetch or close their handle (this matters only for direct use of the driver
  objects; `database/sql` already serializes these calls), and `Driver.Open`
  closes the socket when the OpenDatabase step fails
  ([#89](https://github.com/cubrid-lab/cubrid-go/issues/89)).
* **A statement's handle stays alive while its rows are open.** Closing the
  statement defers `CLOSE_REQ_HANDLE` until its rows are closed, and running it
  again while earlier rows are open uses a separate server handle
  ([#93](https://github.com/cubrid-lab/cubrid-go/issues/93)).
* **Malformed DSN options.** Nonempty `autocommit` and `timeout` values that
  do not parse return an error that names the option and leaves out the
  password ([#122](https://github.com/cubrid-lab/cubrid-go/issues/122)).
* **Non-finite floats.** NaN and infinite `float64` parameters return a
  client-side `*ProgrammingError` instead of SQL the server rejects
  ([#127](https://github.com/cubrid-lab/cubrid-go/issues/127)).

### Documentation

* [Concurrency and reconnects](docs/CONCURRENCY.md): what is safe to share
  between goroutines, how `database/sql` and the driver serialize the requests
  of one connection, which lock protects each piece of connection state, how
  an automatic reconnect interacts with requests in flight, and the known
  limitations ([#89](https://github.com/cubrid-lab/cubrid-go/issues/89)).

## [0.2.1](https://github.com/cubrid-lab/cubrid-go/compare/v0.2.0...v0.2.1) (2026-03-17)

Published under the old module path. See
[docs/releases/v0.2.1.md](docs/releases/v0.2.1.md).

### Documentation

* Remove duplicate pull request templates that differed only in filename
  casing, so Go tooling can build the module archive.

## [0.2.0](https://github.com/cubrid-lab/cubrid-go/compare/v0.1.0...v0.2.0) (2026-03-17)

Published under the old module path. See
[docs/releases/v0.2.0.md](docs/releases/v0.2.0.md).

### Bug Fixes

* Fix CAS protocol handling, GORM auto-increment DDL and unsigned integer type
  mapping.
* Correct temporal documentation, SQL comment interpolation and UTC
  normalization.
* Close query handles in `Exec` and last-insert-ID retrieval to prevent leaks.

### Documentation

* Add API reference, GORM guidance, troubleshooting and connection pool
  documentation.

## [0.1.0] - 2026-03-13

### Fixed
- **Broker port 0 handling**: Reuse broker connection when newPort == 0
- **recv() missing CAS_INFO**: Read dataLen + SizeCASInfo bytes
- **Statement type constants**: Corrected SELECT=21, INSERT=20, UPDATE=22, DELETE=23
- **Server-side bind params**: Switched to client-side SQL interpolation
- **fetchLastInsertID**: Changed to `SELECT LAST_INSERT_ID()` query

### Added
- GORM dialector with full DDL support
- AUTO_INCREMENT DDL emission for GORM models
- Integration tests against live CUBRID instance
- llms.txt for AI agent discoverability
- PRD with Example-first Design Philosophy
