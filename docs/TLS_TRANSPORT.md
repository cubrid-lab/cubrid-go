# TLS to the broker: findings and proposal

**Status:** Findings and a proposal for [#143](https://github.com/cubrid-lab/cubrid-go/issues/143). **Nothing here is implemented.** The driver on `main` connects in plain TCP only, and no DSN parameter for TLS exists.

## What the server does

Measured on 2026-12-28 with a small Go client written for this page (`net` and `crypto/tls`) against disposable containers. The TLS switch is `SSL=ON` in the broker's section of `cubrid_broker.conf`; the default is `OFF`. It applies to the whole broker.

| Server | `SSL` setting exists | TLS connection opened |
|:-------|:---------------------|:----------------------|
| 11.4.7 | yes | yes |
| 11.2.9 | yes | yes |
| 11.0.17 | yes | yes |
| 10.2.19 | yes | yes |

### Negotiation

1. The client sends the usual 10 bytes. The first five are `CUBRS` for TLS instead of `CUBRK`.
2. The broker answers in plain text with the usual 4 bytes.
3. If the answer is 0, the client starts the TLS handshake **on the same socket**. Everything after it, including `OPEN_DATABASE` with the user name and password, is encrypted.

| Client | Broker with `SSL=OFF` | Broker with `SSL=ON` |
|:-------|:----------------------|:---------------------|
| `CUBRK` (plain) | 0, then plain | -1103 |
| `CUBRS` (TLS) | -1103 | 0, then the TLS handshake |

-1103 is `CAS_ER_SSL_TYPE_NOT_ALLOWED` (-10103) in the older numbering, which the broker uses for clients that do not announce the renewed error codes, such as this driver. The two modes never mix, so neither side can fall back by accident. The driver on `main` reports the first case as `broker rejected connection`.

The answer was 0 in every run. A broker that redirects to another port (a positive answer) was not available. The official JDBC driver connects to the new port and starts TLS there; that path is unverified here.

### Versions and certificate

- Offered by all four servers: TLS 1.3, and TLS 1.2 with `ECDHE-RSA-AES128-GCM-SHA256`. They also accepted TLS 1.1 and 1.0, so the client has to set the lower bound.
- The certificate and key are `conf/cas_ssl_cert.crt` and `conf/cas_ssl_cert.key`. On 11.4.7, a replaced pair was used by new connections without a broker restart.
- **The shipped pair cannot protect anything.** The certificate and the private key are byte for byte the same in all four images, so anyone can have the key. The certificate is self-signed with SHA-1 and has no DNS names or addresses. Go refuses it even when it is added as a trusted root.

### Failures

With a certificate from a private CA for `localhost` and `127.0.0.1`, on 11.4.7:

| Case | Result in Go |
|:-----|:-------------|
| CA trusted, name matches (DNS name or address) | connected |
| CA trusted, other name | `certificate is valid for localhost, not other.example` |
| CA not trusted | `certificate signed by unknown authority` |
| Certificate expired (client clock moved forward) | `certificate has expired or is not yet valid` |
| CAS cannot read its key | the answer is still 0, then `first record does not look like a TLS handshake`. The reason is only in the CAS SQL log |

### Does the driver work over TLS?

The driver's live tests also ran through a local forwarder that accepts the driver's plain connection and opens a verified TLS connection to the broker: 20 passed, none skipped or failed, on 11.4.7. That covers queries, bound values, transactions, fetches and cancellation. It does not cover TLS inside the driver.

## Proposal

| DSN parameter | Meaning |
|:--------------|:--------|
| `tls=false` (default) | plain TCP, exactly as today |
| `tls=true` | TLS is required. The chain and the host name are checked. TLS 1.2 or newer |
| `tlsCA=/path/ca.pem` | trust only these roots instead of the system's |
| `tlsServerName=db.example` | the name to check, when it differs from the DSN host |

Rules:

1. **No fallback.** With `tls=true`, an answer of -1103, a failed handshake or an unverified certificate ends the connection attempt. The password is never sent before the handshake is complete.
2. **No switch to skip verification** in the DSN. A server with the shipped certificate has to get its own first. An application with special needs could later pass its own `*tls.Config` through a `driver.Connector`; that is a separate decision.
3. **Any other `tls*` value or combination is a DSN error**, for example `tlsCA` without `tls=true` or an unreadable file.
4. **A reconnect uses the same settings** as the first connection.
5. **The handshake is bounded** by the DSN `timeout` and by the request's context.
6. **Errors say what to do.** -1103 names the mismatch between `tls` and the broker's `SSL` setting. A server that does not start TLS points to the CAS log.

**A driver without this feature does not protect the password.** `parseDSN` ignores options that it does not know, so an older driver accepts a DSN with `tls=true`, connects in plain TCP to a broker with `SSL=OFF`, and reports no error. The rule "no fallback" starts with the first driver version that supports the option. That version is not known yet; it has to be named here and in the DSN reference when the feature is released, and an application that sets `tls=true` must require at least that version in its `go.mod`. A smaller change could come first: reject every `tls*` option until the feature exists. That protects only applications built with a version that has this check.

No new dependency is needed: `crypto/tls` is in the standard library. `conn` already keeps its socket as a `net.Conn`, so framing, cancellation and handles stay as they are.

One retry rule has to be reviewed with the code. `roundTrip` returns `driver.ErrBadConn` only when a write accepted 0 bytes. `tls.Conn.Write` can return 0 after part of a record reached the network. The server cannot decrypt a partial record, so the statement did not run, but this needs a test before it is relied on.

## Tests that an implementation needs

- Live, on a broker with `SSL=ON` and a certificate made for the test: connect, the existing live suite, wrong name, unknown CA, expired certificate, `tls=true` against a plain broker, and a plain DSN against a TLS broker.
- Offline: a DSN with an unknown `tls*` option is refused. With a fake server: nothing but the 10 bytes is sent before the handshake is complete; a canceled context stops a handshake that hangs; no socket stays open after a failure; a reconnect never uses plain TCP.
- Every existing plain test, unchanged.

## Open questions for review

1. Is `tls=true` with full verification only acceptable, given that the shipped certificate always fails?
2. Is a `*tls.Config` option through `Connector` wanted in the first version?
3. Who can check a broker that redirects to another port?
4. Should the driver reject `tls*` options now, before TLS is implemented? A DSN that has such an option today would stop working.

## How to repeat the measurement

```bash
docker run -d --name tls-probe -e CUBRID_DB=testdb -p 33330:33000 cubrid/cubrid:11.4
# after the database is up: set SSL=ON for [%BROKER1], then restart the container
docker exec tls-probe bash -lc 'sed -i "/%BROKER1/,\$ s/^SSL.*/SSL=ON/" $CUBRID/conf/cubrid_broker.conf'
docker restart tls-probe
```

Then send the 10 bytes, read 4 bytes, and hand the same connection to `tls.Client`. Replace `cas_ssl_cert.crt` and `cas_ssl_cert.key` for the verification cases, and keep both files readable by the `cubrid` user.

Reference for the message flow: `BrokerHandler.java` and `SslMode.java` in [CUBRID/cubrid-jdbc](https://github.com/CUBRID/cubrid-jdbc) at `d57d050`. No code was copied.
