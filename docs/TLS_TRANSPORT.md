# TLS to the broker

The driver connects in plain TCP unless the DSN has `tls=true` ([#143](https://github.com/cubrid-lab/cubrid-go/issues/143)). This page says how to use TLS, what the driver guarantees and what real servers do.

## Use

```go
db, err := sql.Open("cubrid", "cubrid://app:secret@db.example.com:33000/production?tls=true&tlsCA=/etc/ssl/cubrid-ca.pem")
```

| DSN option | `Config` field | Meaning |
|:-----------|:---------------|:--------|
| `tls=false` (default) | `TLS: false` | plain TCP |
| `tls=true` | `TLS: true` | TLS is required. The certificate chain and the host name are verified. TLS 1.2 or newer |
| `tlsCA=/path/ca.pem` | `TLSCA` | trust only the CA certificates in this PEM file instead of the system's |
| `tlsServerName=db.example` | `TLSServerName` | the name or IP address to verify, when it differs from the DSN host, for example behind a tunnel |

On the server:

1. Replace `conf/cas_ssl_cert.crt` and `conf/cas_ssl_cert.key` with your own certificate and key. The certificate needs the name or the IP address that clients use as a subject alternative name; Go ignores the common name. **The pair that CUBRID ships does not work and must not be used**, see [Versions and certificate](#versions-and-certificate).
2. Set `SSL=ON` in the broker's section of `cubrid_broker.conf` and restart the broker. It then refuses plain clients. For both kinds of clients, configure two brokers.

## What the driver guarantees with `tls=true`

1. **No fallback.** A broker without TLS, a failed handshake or a certificate that is not verified ends the connection attempt. The driver does not try again in plain text.
2. **No password before a verified handshake.** Only the 10-byte client hello and the broker's 4-byte answer are plain text. They contain no names and no secret.
3. **No option to skip verification.** A server with the shipped certificate has to get its own first.
4. **The connection that carries the session is protected**, on the broker port or, when the broker names another port, on that port.
5. **Unclear options are errors.** `sql.Open` and `NewConnector` reject an unknown option that starts with `tls` (in any case), the names of the JDBC driver (`useSSL`, `sslmode`, `sslca`), an empty or repeated one, `tlsCA` or `tlsServerName` without `tls=true`, and a `tlsCA` file that cannot be read or has no certificate.
6. **A reconnect uses the same settings.** The `tlsCA` file is read once, by `sql.Open` or `NewConnector`; to use a changed file, open the pool again.
7. **Limits are the same as for plain connections.** `timeout` and the caller's context bound the TLS handshake, and an abandoned connection is closed at once.

The driver uses `crypto/tls` of the standard library and needs no other module. Client certificates and a custom `*tls.Config` are not supported.

**An older driver does not protect the password.** Versions without this feature, v0.3.0 and earlier among them, ignore options that they do not know: with `tls=true` they connect in plain TCP to a broker with `SSL=OFF` and report no error. A program that relies on `tls=true` must require a driver version whose release notes list this option.

### Errors

| Error text | Cause |
|:-----------|:------|
| `[-1103] broker rejected connection: tls=true, but the broker accepts only plain connections` | the broker has `SSL=OFF` |
| `[-1103] broker rejected connection: the broker accepts only TLS connections` | the broker has `SSL=ON` and the DSN has no `tls=true` |
| `TLS handshake with ...: ... certificate is valid for ..., not ...` | the certificate does not name the DSN host; use a name that it has, or `tlsServerName` |
| `TLS handshake with ...: ... certificate signed by unknown authority` | the CA is not trusted; set `tlsCA` |
| `TLS handshake with ...: the server did not start TLS` | the CAS could not use its certificate or key. Its SQL log says why, for example `SSL: Certificate validity error (Expired)` |

The error wraps the cause from `crypto/tls`, so `errors.As` finds, for example, an `x509.HostnameError`.

## What the server does

Measured on 2026-12-28, before the driver had TLS, with a small Go client written for this page (`net` and `crypto/tls`) against disposable containers. The TLS switch is `SSL=ON` in the broker's section of `cubrid_broker.conf`; the default is `OFF`. It applies to the whole broker.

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

-1103 is `CAS_ER_SSL_TYPE_NOT_ALLOWED` (-10103) in the older numbering, which the broker uses for clients that do not announce the renewed error codes, such as this driver. The two modes never mix, so neither side can fall back by accident.

The answer was 0 in every run. A broker that redirects to another port (a positive answer) was not available. The official JDBC driver connects to the new port and starts TLS there. This driver does the same; that path is tested only with a simulated broker.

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
| Certificate expired by the client's clock only (moved forward) | `certificate has expired or is not yet valid` |
| Certificate expired by the server's clock | the answer is still 0, then `first record does not look like a TLS handshake`: the CAS refuses to use it. The reason is only in the CAS SQL log |
| CAS cannot read its key | the same as for an expired certificate |

### The driver over TLS

Run on 2026-12-28 on CUBRID 11.4.7 and 10.2.19 with a certificate from a private CA:

- The driver's live tests passed with `tls=true` in the DSN: queries, bound values, transactions, fetches and cancellation.
- `TestLiveTLS` passed: a query, a wrong name, an unknown CA, and a plain DSN on the TLS broker.
- On 11.4.7, an open connection reconnected over TLS after `cubrid broker restart`.

On 11.0 and 11.2, only the small client was run over TLS, not the driver.

### Retries

`roundTrip` returns `driver.ErrBadConn`, which lets `database/sql` run a statement again, only when a write accepted 0 bytes. `tls.Conn.Write` returns 0 also when part of the first TLS record reached the network. The server cannot authenticate a partial record and discards it, so the statement did not run. `TestTLSInterruptedWrite` checks this.

## Limits and open points

- A broker that redirects to another port was not available for a live test.
- CI has no broker with `SSL=ON`. `TestLiveTLS` runs only when `CUBRID_GO_TEST_TLS_DSN` is set, see [CONTRIBUTING.md](../CONTRIBUTING.md#tls-tests).
- A `*tls.Config` field in `Config` (client certificates, other limits) could be added later. It would also allow turning verification off, so it needs its own decision.

## How to repeat the measurement

```bash
docker run -d --name tls-probe -e CUBRID_DB=testdb -p 33330:33000 cubrid/cubrid:11.4
# after the database is up: set SSL=ON for [%BROKER1], then restart the container
docker exec tls-probe bash -lc 'sed -i "/%BROKER1/,\$ s/^SSL.*/SSL=ON/" $CUBRID/conf/cubrid_broker.conf'
docker restart tls-probe
```

To use the driver, run `TestLiveTLS` against it. Without the driver, send the 10 bytes, read 4 bytes, and hand the same connection to `tls.Client`. Replace `cas_ssl_cert.crt` and `cas_ssl_cert.key` for the verification cases, and keep both files readable by the `cubrid` user.

Reference for the message flow: `BrokerHandler.java` and `SslMode.java` in [CUBRID/cubrid-jdbc](https://github.com/CUBRID/cubrid-jdbc) at `d57d050`. No code was copied.
