package cubrid

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseDSN_Options(t *testing.T) {
	tests := []struct {
		name           string
		dsn            string
		wantAutoCommit bool
		wantTimeout    time.Duration
		wantErrSubstr  string
		secret         string
	}{
		{
			name:           "omitted options use defaults",
			dsn:            "cubrid://dba@localhost:33000/testdb",
			wantAutoCommit: true,
			wantTimeout:    30 * time.Second,
		},
		{
			name:           "explicitly empty options use defaults",
			dsn:            "cubrid://dba@localhost:33000/testdb?autocommit=&timeout=",
			wantAutoCommit: true,
			wantTimeout:    30 * time.Second,
		},
		{
			name:           "autocommit false and timeout 2s",
			dsn:            "cubrid://dba@localhost:33000/testdb?autocommit=false&timeout=2s",
			wantAutoCommit: false,
			wantTimeout:    2 * time.Second,
		},
		{
			name:           "percent-encoded options",
			dsn:            "cubrid://localhost/testdb?autocommit=%66alse&timeout=2%73&foo=1%3Bbar%3D2",
			wantAutoCommit: false,
			wantTimeout:    2 * time.Second,
		},
		{
			name:           "autocommit true",
			dsn:            "cubrid://dba@localhost:33000/testdb?autocommit=true",
			wantAutoCommit: true,
			wantTimeout:    30 * time.Second,
		},
		{
			name:          "malformed autocommit returns error without password",
			dsn:           "cubrid://dba:s3cr3t-pass@localhost:33000/testdb?autocommit=flase",
			wantErrSubstr: "autocommit",
			secret:        "s3cr3t-pass",
		},
		{
			name:          "malformed timeout returns error without password",
			dsn:           "cubrid://dba:s3cr3t-pass@localhost:33000/testdb?timeout=30sec",
			wantErrSubstr: "timeout",
			secret:        "s3cr3t-pass",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseDSN(tt.dsn)
			if tt.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("parseDSN(%q) error = nil, want error containing %q", tt.dsn, tt.wantErrSubstr)
				}
				if !strings.Contains(err.Error(), tt.wantErrSubstr) {
					t.Fatalf("parseDSN(%q) error = %q, want substring %q", tt.dsn, err.Error(), tt.wantErrSubstr)
				}
				if tt.secret != "" && strings.Contains(err.Error(), tt.secret) {
					t.Fatalf("parseDSN(%q) error %q leaked credentials", tt.dsn, err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("parseDSN(%q) unexpected error: %v", tt.dsn, err)
			}
			if cfg.autoCommit != tt.wantAutoCommit {
				t.Errorf("autoCommit = %v, want %v", cfg.autoCommit, tt.wantAutoCommit)
			}
			if cfg.timeout != tt.wantTimeout {
				t.Errorf("timeout = %v, want %v", cfg.timeout, tt.wantTimeout)
			}
		})
	}
}

func TestParseDSN_MalformedQuery(t *testing.T) {
	const want = "cubrid: invalid DSN: malformed options; separate them with & and percent-encode special characters"
	for name, query := range map[string]string{
		"invalid timeout escape":          "timeout=%zz",
		"mixed valid and malformed pairs": "autocommit=false&timeout=5s;readTimeout=1s",
		"malformed unknown option":        "foo=1;bar=2&baz=3",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseDSN("cubrid://dba:s3cret@localhost/testdb?" + query)
			if err == nil || err.Error() != want {
				t.Fatalf("parseDSN error = %v, want %q", err, want)
			}
			if errors.Unwrap(err) != nil {
				t.Fatal("malformed query error wraps a parser error that may quote input")
			}
		})
	}
}

func TestParseDSN_InvalidDSNDoesNotLeakPassword(t *testing.T) {
	tests := []struct {
		name          string
		dsn           string
		secret        string
		wantErrPrefix string
	}{
		{
			name:          "invalid escape in password",
			dsn:           "cubrid://dba:s3cr%zz3t-pass@localhost:33000/testdb",
			secret:        "s3cr%zz3t-pass",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "slash in password moves it into the port",
			dsn:           "cubrid://dba:s3cr3t/pass@localhost:33000/testdb",
			secret:        "s3cr3t",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "space in password",
			dsn:           "cubrid://dba:s3cr3t pass@localhost:33000/testdb",
			secret:        "s3cr3t pass",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "control character in password",
			dsn:           "cubrid://dba:s3cr3t\npass@localhost:33000/testdb",
			secret:        "s3cr3t",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "unclosed IPv6 host",
			dsn:           "cubrid://dba:s3cr3t-pass@[::1/testdb",
			secret:        "s3cr3t-pass",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "hash in password",
			dsn:           "cubrid://dba:s3cr3t#pass@localhost:33000/testdb",
			secret:        "s3cr3t",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "question mark after digits moves the password into the timeout option",
			dsn:           "cubrid://dba:1?timeout=s3cr3t-pass@localhost:33000/testdb",
			secret:        "s3cr3t-pass",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "question mark after digits moves the password into the autocommit option",
			dsn:           "cubrid://dba:1?autocommit=s3cr3t-pass@localhost:33000/testdb",
			secret:        "s3cr3t-pass",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "slash then question mark in password",
			dsn:           "cubrid://dba:123/x?s3cr3t@localhost:33000/testdb",
			secret:        "123/x?s3cr3t",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "slash then hash in password",
			dsn:           "cubrid://dba:123/x#s3cr3t@localhost:33000/testdb",
			secret:        "123/x#s3cr3t",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "password value in the timeout option",
			dsn:           "cubrid://dba@localhost:33000/testdb?timeout=s3cr3t-pass",
			secret:        "s3cr3t-pass",
			wantErrPrefix: "cubrid: invalid timeout",
		},
		{
			name:          "password value in the autocommit option",
			dsn:           "cubrid://dba@localhost:33000/testdb?autocommit=s3cr3t-pass",
			secret:        "s3cr3t-pass",
			wantErrPrefix: "cubrid: invalid autocommit",
		},
		{
			name:          "slash after digit-only password moves the rest into the database name",
			dsn:           "cubrid://dba:12345/s3cr3t-pass@localhost:33000/testdb",
			secret:        "s3cr3t-pass",
			wantErrPrefix: "cubrid: invalid DSN",
		},
		{
			name:          "password starting with 0 moved into port 0",
			dsn:           "cubrid://dba:0/s3cr3t@localhost:33000/testdb",
			secret:        "s3cr3t",
			wantErrPrefix: "cubrid: invalid port",
		},
		{
			name:          "digit-only password moved into a port above 65535",
			dsn:           "cubrid://dba:98765/s3cr3t@localhost:33000/testdb",
			secret:        "98765",
			wantErrPrefix: "cubrid: invalid port",
		},
		{
			name:          "digit-only password moved into an out-of-range port",
			dsn:           "cubrid://dba:98765432109876543210/x@localhost:33000/testdb",
			secret:        "98765432109876543210",
			wantErrPrefix: "cubrid: invalid port",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseDSN(tt.dsn)
			if err == nil {
				t.Fatalf("parseDSN error = nil, want error with prefix %q", tt.wantErrPrefix)
			}
			if !strings.HasPrefix(err.Error(), tt.wantErrPrefix) {
				t.Fatalf("parseDSN error = %q, want prefix %q", err.Error(), tt.wantErrPrefix)
			}
			// Check every error in the chain, so a caller that unwraps
			// the error and logs an inner one cannot leak the password.
			for e := err; e != nil; e = errors.Unwrap(e) {
				if strings.Contains(e.Error(), tt.secret) {
					t.Fatalf("parseDSN error chain leaked the password: %q", e.Error())
				}
			}
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				t.Fatalf("parseDSN error wraps *url.Error %q, which echoes the DSN", urlErr.Error())
			}
		})
	}
}

func TestParseDSN_OutOfRangePortKeepsErrRange(t *testing.T) {
	_, err := parseDSN("cubrid://dba@localhost:98765432109876543210/testdb")
	if err == nil {
		t.Fatal("parseDSN error = nil, want out-of-range port error")
	}
	if got, want := err.Error(), "cubrid: invalid port: value out of range"; got != want {
		t.Fatalf("parseDSN error = %q, want %q", got, want)
	}
	if !errors.Is(err, strconv.ErrRange) {
		t.Fatalf("parseDSN error %q does not wrap strconv.ErrRange", err)
	}
}

func TestParseDSN_InvalidAutocommitKeepsErrSyntax(t *testing.T) {
	_, err := parseDSN("cubrid://dba@localhost:33000/testdb?autocommit=flase")
	if err == nil {
		t.Fatal("parseDSN error = nil, want invalid autocommit error")
	}
	if got, want := err.Error(), "cubrid: invalid autocommit: invalid syntax"; got != want {
		t.Fatalf("parseDSN error = %q, want %q", got, want)
	}
	if !errors.Is(err, strconv.ErrSyntax) {
		t.Fatalf("parseDSN error %q does not wrap strconv.ErrSyntax", err)
	}
}

func TestParseDSN_InvalidTimeoutMessage(t *testing.T) {
	_, err := parseDSN("cubrid://dba@localhost:33000/testdb?timeout=30sec")
	if err == nil {
		t.Fatal("parseDSN error = nil, want invalid timeout error")
	}
	if got, want := err.Error(), "cubrid: invalid timeout: not a duration such as 30s"; got != want {
		t.Fatalf("parseDSN error = %q, want %q", got, want)
	}
	if errors.Unwrap(err) != nil {
		t.Fatalf("parseDSN error %q wraps %v, which quotes the value", err, errors.Unwrap(err))
	}
}

func TestParseDSN_PortRange(t *testing.T) {
	tests := []struct {
		name     string
		dsn      string
		wantPort int
		wantErr  string
	}{
		{name: "explicit port 1 accepted", dsn: "cubrid://dba@localhost:1/testdb", wantPort: 1},
		{name: "explicit default port 33000 accepted", dsn: "cubrid://dba@localhost:33000/testdb", wantPort: 33000},
		{name: "explicit port 65535 accepted", dsn: "cubrid://dba@localhost:65535/testdb", wantPort: 65535},
		{name: "omitted port keeps default 33000", dsn: "cubrid://dba@localhost/testdb", wantPort: 33000},
		{name: "port 0 rejected", dsn: "cubrid://dba@localhost:0/testdb",
			wantErr: "cubrid: invalid port: value out of range (must be between 1 and 65535)"},
		{name: "port 65536 rejected", dsn: "cubrid://dba@localhost:65536/testdb",
			wantErr: "cubrid: invalid port: value out of range (must be between 1 and 65535)"},
		{name: "nonnumeric port still rejected", dsn: "cubrid://dba@localhost:abc/testdb",
			wantErr: "cubrid: invalid DSN: cannot parse as a URL"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseDSN(tt.dsn)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("parseDSN(%q) error = %v, want %q", tt.dsn, err, tt.wantErr)
				}
				if tt.wantErr != "cubrid: invalid DSN: cannot parse as a URL" && !errors.Is(err, strconv.ErrRange) {
					t.Fatalf("parseDSN(%q) error %q does not wrap strconv.ErrRange", tt.dsn, err)
				}
				if cfg != nil {
					t.Fatalf("parseDSN(%q) cfg = %#v, want nil on error", tt.dsn, cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDSN(%q) unexpected error: %v", tt.dsn, err)
			}
			if cfg.port != tt.wantPort || cfg.host != "localhost" || cfg.database != "testdb" {
				t.Errorf("parseDSN(%q) = host %q port %d database %q, want localhost %d testdb",
					tt.dsn, cfg.host, cfg.port, cfg.database, tt.wantPort)
			}
		})
	}
}

// readTimeout bounds the reply to FETCH, Commit and Rollback and is off by
// default, like the I/O timeouts of other database/sql drivers. timeout keeps
// its own meaning (connecting, the session probe and the reconnect handshake)
// and its 30 second default.
func TestParseDSN_ReadTimeout(t *testing.T) {
	cfg, err := parseDSN("cubrid://dba@localhost:33000/testdb")
	if err != nil {
		t.Fatalf("parseDSN: %v", err)
	}
	if cfg.readTimeout != 0 || cfg.timeout != 30*time.Second {
		t.Fatalf("defaults: readTimeout %v, timeout %v; want 0 and 30s", cfg.readTimeout, cfg.timeout)
	}
	cfg, err = parseDSN("cubrid://dba@localhost:33000/testdb?timeout=5s&readTimeout=90s")
	if err != nil {
		t.Fatalf("parseDSN: %v", err)
	}
	if cfg.readTimeout != 90*time.Second || cfg.timeout != 5*time.Second {
		t.Fatalf("readTimeout %v, timeout %v; want 90s and 5s", cfg.readTimeout, cfg.timeout)
	}
	_, err = parseDSN("cubrid://dba:s3cr3t-pass@localhost:33000/testdb?readTimeout=90sec")
	if err == nil {
		t.Fatal("parseDSN error = nil, want invalid readTimeout error")
	}
	if got, want := err.Error(), "cubrid: invalid readTimeout: not a duration such as 30s"; got != want {
		t.Fatalf("parseDSN error = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), "s3cr3t-pass") || errors.Unwrap(err) != nil {
		t.Fatalf("parseDSN error %q leaks the password or wraps an error that quotes the value", err)
	}
}

// A negative timeout or readTimeout must be rejected: every consumer only
// acts on a positive value, so a negative one would silently turn the bound
// off, the opposite of what the caller asked for.
func TestParseDSN_RejectsNegativeTimeouts(t *testing.T) {
	for _, opt := range []string{"timeout", "readTimeout"} {
		for _, v := range []string{"-1s", "-5m", "-1ns"} {
			_, err := parseDSN("cubrid://dba:s3cr3t-pass@localhost:33000/testdb?" + opt + "=" + v)
			if err == nil {
				t.Fatalf("%s=%s: parseDSN error = nil, want an error", opt, v)
			}
			if want := "cubrid: invalid " + opt + ": must not be negative"; err.Error() != want {
				t.Fatalf("%s=%s: error %q, want %q", opt, v, err, want)
			}
			if strings.Contains(err.Error(), v) || strings.Contains(err.Error(), "s3cr3t-pass") {
				t.Fatalf("%s=%s: error %q repeats the value or the password", opt, v, err)
			}
		}
		for _, v := range []string{"0", "0s", "1ns", "30s"} {
			if _, err := parseDSN("cubrid://dba@localhost:33000/testdb?" + opt + "=" + v); err != nil {
				t.Fatalf("%s=%s: parseDSN: %v, want it accepted", opt, v, err)
			}
		}
	}
}
func TestParseDSN_AddressVariants(t *testing.T) {
	tests := []struct {
		name, dsn, host, database, user, password string
		port int
	}{
		{name: "IPv6 host with explicit port", dsn: "cubrid://dba:p%40ss@[2001:db8::1]:33123/app", host: "2001:db8::1", port: 33123, database: "app", user: "dba", password: "p@ss"},
		{name: "IPv6 host uses default port", dsn: "cubrid://dba@[2001:db8::2]/app", host: "2001:db8::2", port: 33000, database: "app", user: "dba"},
		{name: "encoded database and credentials", dsn: "cubrid://user:p%2Fss@db.example/app%2Farchive", host: "db.example", port: 33000, database: "app/archive", user: "user", password: "p/ss"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseDSN(tt.dsn)
			if err != nil { t.Fatalf("parseDSN(%q) error = %v", tt.dsn, err) }
			if cfg.host != tt.host || cfg.port != tt.port || cfg.database != tt.database || cfg.user != tt.user || cfg.password != tt.password {
				t.Fatalf("parseDSN(%q) = host=%q port=%d database=%q user=%q password=%q", tt.dsn, cfg.host, cfg.port, cfg.database, cfg.user, cfg.password)
			}
		})
	}
}
