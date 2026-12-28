package cubrid

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// configFor returns a Config that targets f.
func configFor(f *fakeCAS) Config {
	cfg := NewConfig()
	cfg.Host = "127.0.0.1"
	cfg.Port = f.l.Addr().(*net.TCPAddr).Port
	cfg.Database = "testdb"
	cfg.User = "dba"
	return cfg
}

func TestNewConfigMatchesDSNDefaults(t *testing.T) {
	want, err := parseDSN("cubrid://localhost/demodb")
	if err != nil {
		t.Fatal(err)
	}
	cfg := NewConfig()
	cfg.Database = "demodb"
	cn, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := cn.(*connector).cfg; got != *want {
		t.Errorf("NewConnector(NewConfig()) = %+v, want the DSN defaults %+v", got, *want)
	}
}

func TestNewConnectorKeepsEveryField(t *testing.T) {
	want, err := parseDSN("cubrid://app:p%40ss%2Fword@db.example.com:33100/shop?autocommit=false&timeout=5s&readTimeout=7s")
	if err != nil {
		t.Fatal(err)
	}
	cn, err := NewConnector(Config{
		Host: "db.example.com", Port: 33100, Database: "shop", User: "app", Password: "p@ss/word",
		AutoCommit: false, Timeout: 5 * time.Second, ReadTimeout: 7 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cn.(*connector).cfg; got != *want {
		t.Errorf("config = %+v, want %+v", got, *want)
	}
}

func TestNewConnectorRejectsInvalidConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"no host":              {func(c *Config) { c.Host = "" }, "host is required"},
		"no port":              {func(c *Config) { c.Port = 0 }, "invalid port"},
		"port too large":       {func(c *Config) { c.Port = 65536 }, "invalid port"},
		"no database":          {func(c *Config) { c.Database = "" }, "database name is required"},
		"negative timeout":     {func(c *Config) { c.Timeout = -1 }, "invalid timeout"},
		"negative readTimeout": {func(c *Config) { c.ReadTimeout = -1 }, "invalid readTimeout"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := NewConfig()
			cfg.Database = "demodb"
			cfg.Password = "s3cret"
			tc.change(&cfg)
			_, err := NewConnector(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewConnector error = %v, want one containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error contains the password: %v", err)
			}
		})
	}
}

func TestConfigDoesNotPrintPassword(t *testing.T) {
	cfg := NewConfig()
	cfg.Database = "demodb"
	cfg.Password = "s3cret"
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range []any{cfg, &cfg} {
			got := fmt.Sprintf(verb, v)
			if strings.Contains(got, "s3cret") {
				t.Errorf("%s of %T prints the password: %s", verb, v, got)
			}
			if !strings.Contains(got, "demodb") {
				t.Errorf("%s of %T = %s, want the database name in it", verb, v, got)
			}
		}
	}
}

// Structured logs and JSON must not carry the password either: the JSON handler
// of log/slog encodes the exported fields and does not call String.
func TestConfigDoesNotEncodePassword(t *testing.T) {
	cfg := NewConfig()
	cfg.Database = "demodb"
	cfg.Password = "s3cret"
	cn, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	for _, logger := range []*slog.Logger{
		slog.New(slog.NewJSONHandler(&log, nil)),
		slog.New(slog.NewTextHandler(&log, nil)),
	} {
		logger.Info("connecting", "value", cfg, "pointer", &cfg, "connector", cn)
	}
	encoded, err := json.Marshal(struct{ DB Config }{cfg})
	if err != nil {
		t.Fatal(err)
	}
	log.Write(encoded)
	if out := log.String(); strings.Contains(out, "s3cret") {
		t.Errorf("the password is in the output: %s", out)
	} else if !strings.Contains(string(encoded), "demodb") {
		t.Errorf("JSON = %s, want the database name in it", encoded)
	}
}

// TestSQLOpenReportsInvalidDSN: sql.Open calls OpenConnector, so it reports an
// invalid DSN itself, without the password.
func TestSQLOpenReportsInvalidDSN(t *testing.T) {
	for _, dsn := range []string{
		"cubrid://dba:s3cret@localhost:33000/",
		"cubrid://dba:s3cret@localhost:33000/demodb?timeout=soon",
	} {
		db, err := sql.Open("cubrid", dsn)
		if err == nil {
			_ = db.Close()
			t.Errorf("sql.Open reported no error for an invalid DSN")
			continue
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error contains the password: %v", err)
		}
	}
}

func TestOpenDBWithConnector(t *testing.T) {
	f := newFakeCAS(t)
	cn, err := NewConnector(configFor(f))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cn.Driver().(*Driver); !ok {
		t.Errorf("Driver() = %T, want *Driver", cn.Driver())
	}
	db := sql.OpenDB(cn)
	defer func() { _ = db.Close() }()
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

// TestConnectOutlivesItsContext: the context bounds the connecting only.
func TestConnectOutlivesItsContext(t *testing.T) {
	f := newFakeCAS(t)
	cn, err := NewConnector(configFor(f))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	dc, err := cn.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = dc.Close() }()
	cancel()
	c := dc.(*conn)
	if c.reqCtx != nil || !c.reqDeadline.IsZero() {
		t.Errorf("the connection keeps the context of Connect")
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Errorf("Ping after the context of Connect ended: %v", err)
	}
}

// silentBroker accepts one connection and reads the client's 10-byte handshake.
// With a reply it answers and also reads the OpenDatabase request. Then it stays
// silent. accepted reports that the client now waits for an answer, closed that
// the client closed the socket.
func silentBroker(t *testing.T, reply []byte) (port int, accepted, closed <-chan struct{}) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	acc, cl := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		nc, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = nc.Close() }()
		if _, err := io.ReadFull(nc, make([]byte, 10)); err != nil {
			return
		}
		if len(reply) > 0 {
			_, _ = nc.Write(reply)
			if _, err := io.ReadFull(nc, make([]byte, len(WriteOpenDatabase("", "", "")))); err != nil {
				return
			}
		}
		acc <- struct{}{}
		_, _ = io.Copy(io.Discard, nc)
		cl <- struct{}{}
	}()
	return l.Addr().(*net.TCPAddr).Port, acc, cl
}

// TestConnectStopsWithItsContext: a server that accepts the connection and
// then goes silent holds up Connect only until ctx ends, although the
// configured timeout is far away, and the socket is closed.
func TestConnectStopsWithItsContext(t *testing.T) {
	for name, reply := range map[string][]byte{
		"broker handshake": nil,
		"OpenDatabase":     {0, 0, 0, 0}, // port 0: the CAS is on this socket
	} {
		for _, how := range []string{"cancel", "deadline"} {
			t.Run(name+"/"+how, func(t *testing.T) {
				port, accepted, closed := silentBroker(t, reply)
				cfg := NewConfig()
				cfg.Host, cfg.Port, cfg.Database = "127.0.0.1", port, "testdb"
				cfg.Timeout = time.Hour
				cn, err := NewConnector(cfg)
				if err != nil {
					t.Fatal(err)
				}
				db := sql.OpenDB(cn)
				defer func() { _ = db.Close() }()

				want := context.Canceled
				ctx, cancel := context.WithCancel(context.Background())
				if how == "deadline" {
					want = context.DeadlineExceeded
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
				}
				defer cancel()
				got := make(chan error, 1)
				go func() { got <- db.PingContext(ctx) }()
				select {
				case <-accepted:
				case err := <-got:
					t.Fatalf("PingContext = %v before the server had the request", err)
				case <-time.After(10 * time.Second):
					t.Fatal("the server never got the request")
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
					t.Fatal("PingContext still waits after its context ended")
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

// TestConnectToIPv6Host: the broker and the CAS port are both dialed on an IPv6
// address, given in a Config or in brackets in a DSN.
func TestConnectToIPv6Host(t *testing.T) {
	for _, how := range []string{"Config", "DSN"} {
		t.Run(how, func(t *testing.T) {
			l, err := net.Listen("tcp", "[::1]:0")
			if err != nil {
				t.Skipf("no IPv6 loopback: %v", err)
			}
			defer func() { _ = l.Close() }()
			port := l.Addr().(*net.TCPAddr).Port
			accepted := make(chan struct{}, 2)
			go func() {
				// The broker names its own port as the CAS port, so the
				// driver dials it a second time.
				for _, reply := range [][]byte{{0, 0, byte(port >> 8), byte(port)}, nil} {
					nc, err := l.Accept()
					if err != nil {
						return
					}
					accepted <- struct{}{}
					if reply != nil {
						_, _ = io.ReadFull(nc, make([]byte, 10))
						_, _ = nc.Write(reply)
					}
					_ = nc.Close()
				}
			}()

			cfg := NewConfig()
			cfg.Host, cfg.Port, cfg.Database, cfg.Timeout = "::1", port, "testdb", 5*time.Second
			cn, err := NewConnector(cfg)
			if how == "DSN" {
				cn, err = (&Driver{}).OpenConnector(fmt.Sprintf("cubrid://[::1]:%d/testdb?timeout=5s", port))
			}
			if err != nil {
				t.Fatal(err)
			}
			// The second connection is closed at once, so Connect fails.
			_, err = cn.Connect(context.Background())
			if len(accepted) != 2 {
				t.Errorf("the server got %d connections, want 2; Connect = %v", len(accepted), err)
			}
		})
	}
}

func TestConnectWithEndedContextDialsNothing(t *testing.T) {
	port, dialed := fakeBroker(t)
	cfg := NewConfig()
	cfg.Host, cfg.Port, cfg.Database = "127.0.0.1", port, "testdb"
	cn, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cn.Connect(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Connect = %v, want context.Canceled", err)
	}
	select {
	case <-dialed:
		t.Error("Connect dialed with an ended context")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestConnectorIntegration queries the live test database through a Config with the
// values of the integration DSN, on several connections at once.
func TestConnectorIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	want, err := parseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg := NewConfig()
	cfg.Host, cfg.Port, cfg.Database = want.host, want.port, want.database
	cfg.User, cfg.Password = want.user, want.password
	cfg.TLS, cfg.TLSCA, cfg.TLSServerName = want.tls, want.tlsCA, want.tlsServerName
	cn, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(cn)
	defer func() { _ = db.Close() }()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var n int
			if err := db.QueryRowContext(context.Background(), "SELECT 1 + 1").Scan(&n); err != nil || n != 2 {
				t.Errorf("SELECT 1 + 1 = %d, %v", n, err)
			}
		}()
	}
	wg.Wait()
}

// Neither a Config nor a connector, from a Config or from a DSN, prints its password.
func TestPrintingHidesThePassword(t *testing.T) {
	cfg := NewConfig()
	cfg.Database, cfg.User, cfg.Password = "testdb", "app", "s3cret"
	fromConfig, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fromDSN, err := (&Driver{}).OpenConnector("cubrid://app:s3cret@localhost/testdb")
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"Config": cfg, "NewConnector": fromConfig, "OpenConnector": fromDSN} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			got := fmt.Sprintf(verb, v)
			if strings.Contains(got, "s3cret") || !strings.Contains(got, "testdb") {
				t.Errorf("%s with %s = %s", name, verb, got)
			}
		}
	}
}
