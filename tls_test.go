package cubrid

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"database/sql/driver"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testCA is a certificate authority made for one test.
type testCA struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	file string // the CA certificate in PEM, for tlsCA
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "cubrid-go test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &testCA{t: t, cert: cert, key: key, file: file}
}

// server returns the TLS settings of a broker whose certificate is valid until
// notAfter for the DNS name dnsName and, with loopback, for 127.0.0.1.
func (ca *testCA) server(dnsName string, loopback bool, notAfter time.Time) *tls.Config {
	ca.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		ca.t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    time.Now().Add(-2 * time.Hour),
		NotAfter:     notAfter,
		DNSNames:     []string{dnsName},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if loopback {
		template.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, key.Public(), ca.key)
	if err != nil {
		ca.t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

// valid is the broker of a correct setup.
func (ca *testCA) valid() *tls.Config {
	return ca.server("db.example", true, time.Now().Add(time.Hour))
}

// recordingProxy forwards TCP connections to target and records what the
// client sends, so a test can check what an observer of the network sees.
type recordingProxy struct {
	port   int
	mu     sync.Mutex
	conns  int
	sent   bytes.Buffer
	closed chan struct{} // gets a value when the client has closed a connection
}

func newRecordingProxy(t *testing.T, target int) *recordingProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p := &recordingProxy{port: l.Addr().(*net.TCPAddr).Port, closed: make(chan struct{}, 16)}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.conns++
			p.mu.Unlock()
			server, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", target))
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() {
				_, _ = io.Copy(client, server)
				// Only end the sending side: the client itself must close
				// the connection for closed to be signaled.
				_ = client.(*net.TCPConn).CloseWrite()
			}()
			go func() {
				_, _ = io.Copy(io.MultiWriter(p, server), client)
				// The server may be gone; read on until the client closes.
				_, _ = io.Copy(p, client)
				_, _ = client.Close(), server.Close()
				p.closed <- struct{}{}
			}()
		}
	}()
	return p
}

func (p *recordingProxy) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent.Write(b)
}

func (p *recordingProxy) seen() (conns int, sent []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conns, append([]byte(nil), p.sent.Bytes()...)
}

func (p *recordingProxy) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-p.closed:
	case <-time.After(10 * time.Second):
		t.Error("the client left the socket open")
	}
}

const tlsTestPassword = "s3cret-pw"

func tlsDSN(port int, options string) string {
	return fmt.Sprintf("cubrid://dba:%s@127.0.0.1:%d/testdb?timeout=10s%s", tlsTestPassword, port, options)
}

func openDSN(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("cubrid", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// redirector is a broker that answers the client hello with the port of a
// second listener, where the CAS session, TLS handshake included, starts
// without another hello. serve handles a connection to that port.
func redirector(t *testing.T, serve func(nc net.Conn)) (port int, hellos chan string) {
	t.Helper()
	broker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cas, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = broker.Close(), cas.Close() })
	hellos = make(chan string, 16)
	go func() {
		for {
			nc, err := broker.Accept()
			if err != nil {
				return
			}
			hello := make([]byte, 10)
			if _, err := io.ReadFull(nc, hello); err == nil {
				hellos <- string(hello[:5])
				_, _ = nc.Write(brokerReply(int32(cas.Addr().(*net.TCPAddr).Port)))
			}
			_ = nc.Close()
		}
	}()
	go func() {
		for {
			nc, err := cas.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = nc.Close() }()
				serve(nc)
			}()
		}
	}()
	return broker.Addr().(*net.TCPAddr).Port, hellos
}

// TestTLSQuery runs a query over TLS and checks that the network sees the
// client hello and TLS records only, not the password, the user or the SQL.
func TestTLSQuery(t *testing.T) {
	ca := newTestCA(t)
	for name, tc := range map[string]struct{ options string }{
		"IP address of the host": {"&tls=true&tlsCA=" + url.QueryEscape(ca.file)},
		"tlsServerName":          {"&tls=true&tlsServerName=db.example&tlsCA=" + url.QueryEscape(ca.file)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCAS(t)
			f.setTLS(ca.valid())
			proxy := newRecordingProxy(t, f.port())
			db := openDSN(t, tlsDSN(proxy.port, tc.options))
			var n int
			if err := db.QueryRow("SELECT secret_column").Scan(&n); err != nil {
				t.Fatalf("query over TLS: %v", err)
			}
			_, sent := proxy.seen()
			if !bytes.HasPrefix(sent, []byte("CUBRS")) || len(sent) < 11 || sent[10] != 0x16 {
				t.Errorf("the client did not send the TLS hello and then a TLS handshake record: % x", sent[:min(len(sent), 16)])
			}
			for _, secret := range []string{tlsTestPassword, "testdb", "secret_column"} {
				if bytes.Contains(sent, []byte(secret)) {
					t.Errorf("%q was sent in plain text", secret)
				}
			}
		})
	}
}

// TestTLSWithConfig: the fields of a Config do what the DSN options do.
func TestTLSWithConfig(t *testing.T) {
	ca := newTestCA(t)
	f := newFakeCAS(t)
	f.setTLS(ca.valid())
	cfg := configFor(f)
	cfg.TLS, cfg.TLSCA, cfg.TLSServerName = true, ca.file, "db.example"
	cn, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dc, err := cn.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = dc.Close() }()
	if _, ok := dc.(*conn).socket.(*tls.Conn); !ok {
		t.Errorf("the socket is %T, want *tls.Conn", dc.(*conn).socket)
	}

	cfg.TLSServerName = "other.example"
	if cn, err = NewConnector(cfg); err != nil {
		t.Fatal(err)
	}
	var wrongName x509.HostnameError
	if dc, err := cn.Connect(context.Background()); !errors.As(err, &wrongName) {
		t.Errorf("Connect with another TLSServerName = %v, %v, want an x509.HostnameError", dc, err)
	}
}

// TestTLSOnRedirectedPort: when the broker names another port, the TLS
// handshake and the verification take place on that connection.
func TestTLSOnRedirectedPort(t *testing.T) {
	ca := newTestCA(t)
	f := newFakeCAS(t)
	f.setTLS(ca.valid())
	port, hellos := redirector(t, func(nc net.Conn) { f.serveSession(1, nc) })

	db := openDSN(t, tlsDSN(port, "&tls=true&tlsCA="+url.QueryEscape(ca.file)))
	if err := db.Ping(); err != nil {
		t.Fatalf("Ping over a redirected TLS connection: %v", err)
	}
	if got := <-hellos; got != "CUBRS" {
		t.Errorf("client hello = %q, want CUBRS", got)
	}

	db = openDSN(t, tlsDSN(port, "&tls=true&tlsServerName=other.example&tlsCA="+url.QueryEscape(ca.file)))
	var wrongName x509.HostnameError
	if err := db.Ping(); !errors.As(err, &wrongName) {
		t.Errorf("Ping with a wrong name on the redirected port = %v, want an x509.HostnameError", err)
	}
}

// TestTLSFailsClosed: every problem with TLS ends the attempt. The driver does
// not try again in plain text, sends no password and closes the socket.
func TestTLSFailsClosed(t *testing.T) {
	ca, otherCA := newTestCA(t), newTestCA(t)
	is := func(target any) func(error) bool {
		return func(err error) bool { return errors.As(err, target) }
	}
	says := func(text string) func(error) bool {
		return func(err error) bool { return strings.Contains(err.Error(), text) }
	}
	old := ca.valid()
	old.MinVersion, old.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
	for name, tc := range map[string]struct {
		server  *tls.Config // nil: a broker with SSL=OFF
		options string
		matches func(error) bool
	}{
		"wrong host name": {
			server:  ca.server("db.example", false, time.Now().Add(time.Hour)),
			matches: is(new(x509.HostnameError)),
		},
		"wrong tlsServerName": {
			server:  ca.valid(),
			options: "&tlsServerName=other.example",
			matches: is(new(x509.HostnameError)),
		},
		"unknown CA": {
			server:  otherCA.valid(),
			matches: is(new(x509.UnknownAuthorityError)),
		},
		"expired certificate": {
			server: ca.server("db.example", true, time.Now().Add(-time.Hour)),
			matches: func(err error) bool {
				var e x509.CertificateInvalidError
				return errors.As(err, &e) && e.Reason == x509.Expired
			},
		},
		"TLS 1.1 only": {
			server:  old,
			matches: says("protocol version"),
		},
		"plain broker": {
			matches: says("[-1103] broker rejected connection: tls=true, but the broker accepts only plain connections"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCAS(t)
			f.setTLS(tc.server)
			proxy := newRecordingProxy(t, f.port())
			db := openDSN(t, tlsDSN(proxy.port, "&tls=true&tlsCA="+url.QueryEscape(ca.file)+tc.options))
			err := db.Ping()
			if err == nil || !tc.matches(err) {
				t.Errorf("Ping = %v, not the expected error", err)
			}
			var opErr *OperationalError
			if !errors.As(err, &opErr) {
				t.Errorf("Ping = %T, want an *OperationalError in its chain", err)
			}
			proxy.waitClosed(t)
			conns, sent := proxy.seen()
			if conns != 1 {
				t.Errorf("the driver opened %d connections, want 1: it must not try again in another mode", conns)
			}
			if bytes.Contains(sent, []byte(tlsTestPassword)) {
				t.Error("the password was sent in plain text")
			}
		})
	}
}

// TestTLSUntrustedWithoutCAFile: without tlsCA the system's roots decide, and
// they do not know the test's CA.
func TestTLSUntrustedWithoutCAFile(t *testing.T) {
	f := newFakeCAS(t)
	f.setTLS(newTestCA(t).valid())
	err := openDSN(t, tlsDSN(f.port(), "&tls=true")).Ping()
	var verify *tls.CertificateVerificationError
	if !errors.As(err, &verify) {
		t.Errorf("Ping = %v, want a certificate verification error", err)
	}
}

// TestTLSServerWithoutTLS: a server that agrees to TLS and then does not speak
// it gets the start of a handshake and no password.
func TestTLSServerWithoutTLS(t *testing.T) {
	for name, answer := range map[string][]byte{
		"plain error reply": outTranPacket([]byte{0xff, 0xff, 0xff, 0xff}),
		"closed socket":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			got := make(chan []byte, 1)
			port, _ := redirector(t, func(nc net.Conn) {
				buf := make([]byte, 5)
				_, _ = io.ReadFull(nc, buf)
				if answer == nil {
					_ = nc.Close()
					got <- buf
					return
				}
				_, _ = nc.Write(answer)
				rest, _ := io.ReadAll(nc)
				got <- append(buf, rest...)
			})
			err := openDSN(t, tlsDSN(port, "&tls=true")).Ping()
			if err == nil || !strings.Contains(err.Error(), "did not start TLS") {
				t.Errorf("Ping = %v, want an error that says that the server did not start TLS", err)
			}
			if sent := <-got; sent[0] != 0x16 || bytes.Contains(sent, []byte(tlsTestPassword)) {
				t.Errorf("the client sent something other than a handshake: %q", sent)
			}
		})
	}
}

// TestPlainDSNOnTLSBroker: a plain connection stays plain and is refused; the
// error names the option.
func TestPlainDSNOnTLSBroker(t *testing.T) {
	f := newFakeCAS(t)
	f.setTLS(newTestCA(t).valid())
	for _, options := range []string{"", "&tls=false"} {
		proxy := newRecordingProxy(t, f.port())
		err := openDSN(t, tlsDSN(proxy.port, options)).Ping()
		var opErr *OperationalError
		if !errors.As(err, &opErr) || opErr.Code != -1103 || !strings.Contains(err.Error(), "set tls=true") {
			t.Errorf("Ping with %q = %v, want error -1103 that names tls=true", options, err)
		}
		if _, sent := proxy.seen(); !bytes.Equal(sent, WriteClientInfoExchange()) {
			t.Errorf("the client sent % x, want the plain hello only", sent)
		}
	}
}

// TestTLSHandshakeIsBounded: a server that goes silent in the TLS handshake
// holds up a connection attempt only until the caller's context ends or the
// configured timeout passes. The socket is then closed.
func TestTLSHandshakeIsBounded(t *testing.T) {
	for _, where := range []string{"broker port", "CAS port"} {
		for _, how := range []string{"cancel", "deadline", "timeout"} {
			t.Run(where+"/"+how, func(t *testing.T) {
				accepted, closed := make(chan struct{}, 1), make(chan struct{}, 1)
				silent := func(nc net.Conn) {
					_, _ = io.ReadFull(nc, make([]byte, 5)) // the first record's header
					accepted <- struct{}{}
					_, _ = io.Copy(io.Discard, nc)
					closed <- struct{}{}
				}
				var port int
				if where == "CAS port" {
					port, _ = redirector(t, silent)
				} else {
					l, err := net.Listen("tcp", "127.0.0.1:0")
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = l.Close() }()
					port = l.Addr().(*net.TCPAddr).Port
					go func() {
						nc, err := l.Accept()
						if err != nil {
							return
						}
						defer func() { _ = nc.Close() }()
						_, _ = io.ReadFull(nc, make([]byte, 10))
						_, _ = nc.Write(brokerReply(0))
						silent(nc)
					}()
				}
				cfg := NewConfig()
				cfg.Host, cfg.Port, cfg.Database, cfg.TLS = "127.0.0.1", port, "testdb", true
				cfg.Timeout = time.Hour
				ctx, cancel := context.WithCancel(context.Background())
				want := context.Canceled
				switch how {
				case "deadline":
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
					want = context.DeadlineExceeded
				case "timeout":
					cfg.Timeout = 200 * time.Millisecond
					want = os.ErrDeadlineExceeded
				}
				defer cancel()
				cn, err := NewConnector(cfg)
				if err != nil {
					t.Fatal(err)
				}
				db := sql.OpenDB(cn)
				defer func() { _ = db.Close() }()
				got := make(chan error, 1)
				go func() { got <- db.PingContext(ctx) }()
				select {
				case <-accepted:
				case <-time.After(10 * time.Second):
					t.Fatal("the client never started the TLS handshake")
				}
				if how == "cancel" {
					cancel()
				}
				select {
				case err := <-got:
					if !errors.Is(err, want) {
						t.Errorf("PingContext = %v, want %v", err, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("PingContext still waits for the TLS handshake")
				}
				select {
				case <-closed:
				case <-time.After(10 * time.Second):
					t.Error("the socket of the abandoned connection stays open")
				}
			})
		}
	}
}

// TestTLSReconnect: a reconnect inside a connection uses the same TLS settings.
func TestTLSReconnect(t *testing.T) {
	ca := newTestCA(t)
	connect := func(t *testing.T) (*fakeCAS, *recordingProxy, *conn) {
		f := newFakeCAS(t)
		f.setTLS(ca.valid())
		proxy := newRecordingProxy(t, f.port())
		dc, err := (&Driver{}).Open(tlsDSN(proxy.port, "&tls=true&tlsCA="+url.QueryEscape(ca.file)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dc.Close() })
		return f, proxy, dc.(*conn)
	}

	t.Run("after a broker restart", func(t *testing.T) {
		f, proxy, c := connect(t)
		f.restart()
		if err := c.Ping(context.Background()); err != nil {
			t.Fatalf("Ping after a restart: %v", err)
		}
		if conns, _ := proxy.seen(); conns != 2 || c.generation != 2 {
			t.Errorf("%d connections and generation %d, want 2 and 2", conns, c.generation)
		}
		if _, ok := c.socket.(*tls.Conn); !ok {
			t.Errorf("the socket after the reconnect is %T, want *tls.Conn", c.socket)
		}
	})

	t.Run("canceled in the TLS handshake", func(t *testing.T) {
		f, _, c := connect(t)
		inHandshake, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		config := f.tlsConfig()
		f.setTLS(&tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			close(inHandshake)
			<-release
			return config, nil
		}})
		f.restart()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-inHandshake
			cancel()
		}()
		if err := c.Ping(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Ping = %v, want context.Canceled", err)
		}
		if c.IsValid() {
			t.Error("the connection stays usable after an interrupted reconnect")
		}
	})

	t.Run("to a broker without TLS", func(t *testing.T) {
		f, proxy, c := connect(t)
		f.setTLS(nil)
		f.restart()
		if err := c.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "-1103") {
			t.Errorf("Ping = %v, want error -1103", err)
		}
		if conns, sent := proxy.seen(); conns != 2 || bytes.Contains(sent, []byte(tlsTestPassword)) {
			t.Errorf("%d connections, want 2, and the password must not be in plain text", conns)
		}
	})
}

// limitedConn fails a Write once it has let budget bytes through, as a socket
// that breaks in the middle of a write. A negative budget means no limit.
type limitedConn struct {
	net.Conn
	budget int
	writes int
}

var errBrokenWrite = errors.New("connection broke during the write")

func (l *limitedConn) Write(b []byte) (int, error) {
	l.writes++
	if l.budget < 0 {
		return l.Conn.Write(b)
	}
	n := min(l.budget, len(b))
	l.budget -= n
	if n > 0 {
		if _, err := l.Conn.Write(b[:n]); err != nil {
			return 0, err
		}
	}
	if n < len(b) {
		return n, errBrokenWrite
	}
	return n, nil
}

// TestTLSInterruptedWrite checks the retry rule of roundTrip with TLS:
// driver.ErrBadConn, which lets database/sql run the statement again, only if
// the server cannot have read any of the request.
func TestTLSInterruptedWrite(t *testing.T) {
	ca := newTestCA(t)
	for name, tc := range map[string]struct {
		budget  int
		readAny bool // the server decrypts part of the request
	}{
		"nothing sent":             {0, false},
		"part of the first record": {100, false},
		"first of several records": {17000, true},
	} {
		t.Run(name, func(t *testing.T) {
			client, server := net.Pipe()
			defer func() { _, _ = client.Close(), server.Close() }()
			plain := make(chan int, 1)
			go func() {
				sc := tls.Server(server, ca.valid())
				_ = sc.Handshake()
				b, _ := io.ReadAll(sc)
				plain <- len(b)
			}()
			limited := &limitedConn{Conn: client, budget: -1}
			cfg := &config{host: "127.0.0.1", tls: true, tlsCA: ca.file}
			if err := cfg.setupTLS(); err != nil {
				t.Fatal(err)
			}
			c := &conn{socket: limited, tlsConfig: cfg.tlsConfig}
			if err := c.startTLS(context.Background(), "test"); err != nil {
				t.Fatal(err)
			}
			limited.budget = tc.budget
			_, err := c.roundTrip(make([]byte, 40000)) // more than two records
			if got := errors.Is(err, driver.ErrBadConn); got == tc.readAny {
				t.Errorf("roundTrip = %v; retry allowed: %t, want %t", err, got, !tc.readAny)
			}
			if !c.closed {
				t.Error("the connection was not retired")
			}
			if n := <-plain; (n > 0) != tc.readAny {
				t.Errorf("the server read %d bytes of the request", n)
			}
		})
	}
}

// TestTLSRetireClosesAtOnce: giving up a connection writes nothing more to it.
// The closing alert of TLS could wait for a peer that no longer reads.
func TestTLSRetireClosesAtOnce(t *testing.T) {
	ca := newTestCA(t)
	f := newFakeCAS(t)
	f.setTLS(ca.valid())
	dc, err := (&Driver{}).Open(tlsDSN(f.port(), "&tls=true&tlsCA="+url.QueryEscape(ca.file)))
	if err != nil {
		t.Fatal(err)
	}
	c := dc.(*conn)
	raw := c.socket.(*tls.Conn).NetConn()
	c.retireTransport()
	if err := raw.SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the TCP socket is still open: %v", err)
	}

	client, server := net.Pipe()
	defer func() { _ = server.Close() }()
	go func() { _ = tls.Server(server, ca.valid()).Handshake() }()
	counted := &limitedConn{Conn: client, budget: -1}
	cfg := &config{host: "127.0.0.1", tls: true, tlsCA: ca.file}
	if err := cfg.setupTLS(); err != nil {
		t.Fatal(err)
	}
	c = &conn{socket: counted, tlsConfig: cfg.tlsConfig}
	if err := c.startTLS(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	before := counted.writes
	c.retireTransport()
	if counted.writes != before {
		t.Error("retiring the connection wrote to it")
	}
}

func TestTLSOptions(t *testing.T) {
	caFile := newTestCA(t).file
	for _, tc := range []struct {
		options, serverName string
		ownRoots            bool
	}{
		{"", "", false},
		{"?tls=false", "", false},
		{"?tls=true", "db.example", false},
		{"?tls=1&tlsServerName=10.0.0.7", "10.0.0.7", false},
		{"?tlsCA=" + url.QueryEscape(caFile) + "&tls=true", "db.example", true},
	} {
		cfg, err := parseDSN("cubrid://dba@db.example/testdb" + tc.options)
		if err != nil {
			t.Errorf("%q: %v", tc.options, err)
			continue
		}
		got := cfg.tlsConfig
		if tc.serverName == "" {
			if got != nil {
				t.Errorf("%q turns TLS on", tc.options)
			}
			continue
		}
		if got == nil || got.ServerName != tc.serverName || (got.RootCAs != nil) != tc.ownRoots ||
			got.MinVersion != tls.VersionTLS12 || got.InsecureSkipVerify {
			t.Errorf("%q gives the TLS settings %+v", tc.options, got)
		}
	}
}

func TestInvalidTLSOptions(t *testing.T) {
	notPEM := filepath.Join(t.TempDir(), "not.pem")
	if err := os.WriteFile(notPEM, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	for options, want := range map[string]string{
		"tls=maybe-s3cret":                          "invalid tls: invalid syntax",
		"tls=":                                      "invalid tls: empty value",
		"tls=skip-verify":                           "invalid tls",
		"tls=true&tls=false":                        "invalid tls: given more than once",
		"TLS=true":                                  "unknown tls option",
		"tls=true&tlsca=/s3cret":                    "unknown tls option",
		"tls=true&tlsInsecureSkipVerify=true":       "unknown tls option",
		"tls-s3cret=1":                              "unknown tls option",
		"useSSL=true":                               "unknown TLS option",
		"sslmode=verify-full&sslca=/s3cret":         "unknown TLS option",
		"timeout=5s;tls=true":                       "malformed options",
		"timeout=5s;useSSL=true":                    "malformed options",
		"tls=true&x=%zz":                            "malformed options",
		"tlsCA=/s3cret":                             "need tls=true",
		"tls=false&tlsCA=/s3cret":                   "need tls=true",
		"tlsServerName=s3cret":                      "need tls=true",
		"tls=true&tlsCA=":                           "invalid tlsCA: empty value",
		"tls=true&tlsServerName=":                   "invalid tlsServerName: empty value",
		"tls=true&tlsCA=/no/such/s3cret":            "invalid tlsCA: cannot read the file",
		"tls=true&tlsCA=" + url.QueryEscape(notPEM): "the file has no PEM certificate",
	} {
		_, err := parseDSN("cubrid://dba:s3cret@localhost/testdb?" + options)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error = %v, want one containing %q", options, err, want)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%q: the error repeats a value: %v", options, err)
		}
	}
	if _, err := parseDSN("cubrid://localhost/testdb?tls=true&tlsCA=/no/such/file"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing tlsCA file gives %v, want fs.ErrNotExist in its chain", err)
	}
	// Other malformed or unknown options are ignored, as before.
	if _, err := parseDSN("cubrid://localhost/testdb?foo=1;bar=2&baz=3"); err != nil {
		t.Errorf("a DSN without TLS options is now an error: %v", err)
	}

	for name, change := range map[string]func(*Config){
		"TLSCA without TLS":         func(c *Config) { c.TLSCA = "/ca.pem" },
		"TLSServerName without TLS": func(c *Config) { c.TLSServerName = "db.example" },
		"unreadable TLSCA":          func(c *Config) { c.TLS, c.TLSCA = true, "/no/such/file" },
	} {
		cfg := NewConfig()
		cfg.Database = "testdb"
		change(&cfg)
		if _, err := NewConnector(cfg); err == nil {
			t.Errorf("NewConnector accepts %s", name)
		}
	}
}

// TestLiveTLS needs a CUBRID broker with SSL=ON and a certificate that the DSN
// in CUBRID_GO_TEST_TLS_DSN trusts, so it runs only when that is set; see
// CONTRIBUTING.md. CI does not run it.
func TestLiveTLS(t *testing.T) {
	dsn := os.Getenv("CUBRID_GO_TEST_TLS_DSN")
	if dsn == "" {
		t.Skip("CUBRID_GO_TEST_TLS_DSN is not set")
	}
	good, err := parseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if !good.tls {
		t.Fatal("CUBRID_GO_TEST_TLS_DSN has no tls=true")
	}
	ping := func(change func(*config)) error {
		cfg := *good
		change(&cfg)
		cfg.tlsConfig = nil
		if err := cfg.setupTLS(); err != nil {
			t.Fatal(err)
		}
		db := sql.OpenDB(&connector{cfg: cfg})
		defer func() { _ = db.Close() }()
		return db.Ping()
	}

	db := openDSN(t, dsn)
	var n int
	if err := db.QueryRow("SELECT ? + 1", 41).Scan(&n); err != nil || n != 42 {
		t.Fatalf("SELECT ? + 1 = %d, %v", n, err)
	}
	var wrongName x509.HostnameError
	if err := ping(func(c *config) { c.tlsServerName = "wrong.example" }); !errors.As(err, &wrongName) {
		t.Errorf("wrong name: %v, want an x509.HostnameError", err)
	}
	var unknownCA x509.UnknownAuthorityError
	if err := ping(func(c *config) { c.tlsCA = newTestCA(t).file }); !errors.As(err, &unknownCA) {
		t.Errorf("another CA: %v, want an x509.UnknownAuthorityError", err)
	}
	err = ping(func(c *config) { c.tls, c.tlsCA, c.tlsServerName = false, "", "" })
	if err == nil || !strings.Contains(err.Error(), "set tls=true") {
		t.Errorf("plain connection to the TLS broker: %v, want error -1103 that names tls=true", err)
	}
}
