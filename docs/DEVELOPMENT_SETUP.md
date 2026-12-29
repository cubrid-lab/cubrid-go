# Development setup — Go CUBRID database/sql driver

> **Status:** Derived from `go.mod`, `Makefile`, CI and checked-in Compose. Commands are instructions, **not evidence of executed tests**. [ADR 0005](adr/0005-development-setup.md) is Proposed.

## Dependencies and offline quickstart

- Go **1.21 or later**, matching `go.mod` and CI's Go 1.21/1.22 lanes; a current developer Go toolchain may be newer, but older-version support requires CI evidence.
- Optional Docker Compose for a real CUBRID broker. The Go module is built and tested with its documented Go toolchain.
- **Module path:** starting with `v0.3.0` the module path is `github.com/cubrid-lab/cubrid-go`, matching the repository. Releases up to and including `v0.2.1` were published as `github.com/cubrid-labs/cubrid-go`; they stay fetchable under that old path, but new code must import `github.com/cubrid-lab/cubrid-go`. See the [v0.3.0 upgrade notes](releases/v0.3.0.md#upgrade-notes) and [#57](https://github.com/cubrid-lab/cubrid-go/issues/57).

```sh
git clone https://github.com/cubrid-lab/cubrid-go.git
cd cubrid-go
go version
go mod download
go vet ./...
go test -short ./...
(cd dialector && go vet ./... && go test -short ./...)
```

Optional checks: `go test -race -short ./...`, `go build ./...`, `make doctor`. Avoid `make check` as a **read-only** setup check: the current target depends on `make fmt` which invokes `gofmt -w .` and rewrites files. For a nonmutating formatting check, inspect `gofmt -l .` output; run a formatter deliberately when implementing code.

## Real CUBRID on an isolated local environment

The repository contains `docker-compose.yml` using `cubrid/cubrid:${CUBRID_VERSION:-11.4}` (set `CUBRID_VERSION` to diagnose another version), `CUBRID_DB=testdb` and host port 33000. The service health check executes SQL using `csql`; also verify the actual broker is reachable before treating the integration suite as executed.

```sh
docker compose up -d
export CUBRID_GO_TEST_DSN='cubrid://dba:@localhost:33000/testdb?autocommit=true'
go test -v -run Integration ./...
docker compose down
```

The live tests connect to `cubrid://dba:@localhost:33000/testdb?autocommit=true` unless the
test-only `CUBRID_GO_TEST_DSN` variable names another Go `cubrid://` URL. CI uses the default
DSN. The user of the URL needs DBA privileges, because some tests create users. The JDBC-style `CUBRID_TEST_DSN` is not read by the Go integration helper. One test makes the
server link to itself at `localhost:33000`; set `CUBRID_GO_TEST_LINK_ADDR` to another `host:port` if
the server reaches its own broker elsewhere. Each test creates its own
tables named `go_test_<purpose>_<random hex>` with a plain `CREATE TABLE` and drops only those in
`t.Cleanup`; it never drops or reuses a pre-existing table (such as a fixed `go_test_basic`), and a
failing cleanup `DROP` fails the test.

`TestDialectorIntegration` also runs the live tests of the GORM dialector, which `./...` does not
reach. They are in `dialector/` behind the build tag `integration`, use the same DSN, and name their
tables `go_test_<random hex>_<model>`. To run them alone:
`(cd dialector && go test -tags integration -v -run Integration ./...)`.

Use a disposable test DB only. Ordinary CI runs the integration tests against a single CUBRID 11.4 server (the moving `11.4` image tag; the job summary records the image digest and engine version). That is not evidence for 10.x, 11.0 or 11.2, and not comprehensive 10.2–11.4 evidence; no job that runs on pull requests covers the older versions. The manual workflow [`release-preflight.yml`](../.github/workflows/release-preflight.yml) runs the same live tests on 10.2, 11.0, 11.2 and 11.4 for one release candidate commit (see [RELEASE_PROCESS.md](RELEASE_PROCESS.md#3-preflight-and-merge)). CI fails the job if no `Integration` test passes or if a top-level live test is skipped. Record actual test names/case counts, Go version, database version and skips. An integration test job that executes zero meaningful queries is not passing DB evidence. Do not infer that a healthy container alone establishes correctness.

## Integration with the ORM and distribution

`cubrid-go` owns `database/sql` CAS communication, and GORM support is the separate module `github.com/cubrid-lab/cubrid-go/dialector` in the `dialector/` directory. Keep GORM code and dependencies out of the root module. External consumer tests must use the **actual module import path**, including the repository/module mismatch; Go v2+ requires `/v2`.

## Setup readiness criteria

- [ ] Go toolchain and module dependencies resolve on a clean checkout, without forced `go mod tidy` changes.
- [ ] `go vet`, unit tests (root and `dialector/` modules) and relevant race check succeed, with evidence.
- [ ] CUBRID broker and real integration case count are documented separately; no skipped cases reported as passes.
- [ ] Existing module path identity is understood before any change.
- [ ] [Design sign-off PR #61](https://github.com/cubrid-lab/cubrid-go/pull/61), [real DB test issue #63](https://github.com/cubrid-lab/cubrid-go/issues/63) and [release policy](RELEASE_POLICY.md) remain the next gates.
