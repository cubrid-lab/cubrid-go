// Package cubrid provides a pure-Go database/sql driver for CUBRID databases.
//
// DSN format:
//
//	cubrid://user:password@host:port/database[?autocommit=true&tls=true]
//
// Example:
//
//	db, err := sql.Open("cubrid", "cubrid://dba:@localhost:33000/demodb")
//
// GORM example:
//
//	import (
//	    "gorm.io/gorm"
//	    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
//	)
//
//	db, err := gorm.Open(cubrid.Open("cubrid://dba:@localhost:33000/demodb"), &gorm.Config{})
//
// # Protocol code
//
// The exported identifiers of packet.go, protocol.go and constants.go are the
// driver's own implementation of the CAS wire protocol: the Write* and Parse*
// functions, their result types, PacketReader, PacketWriter, ColumnMetaData,
// ResultInfo and all constants. They are internal although they are exported.
// Do not use them: any 0.x release may change or remove them.
package cubrid

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func init() {
	sql.Register("cubrid", &Driver{})
}

// Driver implements driver.Driver and driver.DriverContext.
type Driver struct{}

// Open parses the DSN and returns a new connection. database/sql uses
// OpenConnector instead.
func (d *Driver) Open(dsn string) (driver.Conn, error) {
	cn, err := d.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return cn.Connect(context.Background())
}

// config holds parsed DSN parameters.
type config struct {
	host     string
	port     int
	database string
	user     string
	password string
	timeout  time.Duration
	// readTimeout bounds the wait for a reply to a request that takes no
	// context (FETCH, Commit, Rollback). 0, the default, means no bound.
	readTimeout time.Duration
	autoCommit  bool
	// tls, tlsCA and tlsServerName are the DSN parameters of the same names;
	// tlsConfig is what setupTLS made of them, nil without TLS.
	tls           bool
	tlsCA         string
	tlsServerName string
	tlsConfig     *tls.Config
}

// defaultConfig returns the values of the DSN parts that a DSN leaves out.
func defaultConfig() *config {
	return &config{
		host:       "localhost",
		port:       33000,
		autoCommit: true,
		timeout:    30 * time.Second,
	}
}

// parseDSN parses a CUBRID DSN URL:
// cubrid://[user[:password]]@host[:port]/database[?autocommit=true&timeout=30s&readTimeout=0&tls=false]
func parseDSN(dsn string) (*config, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		// Neither the DSN nor the *url.Error is included: both can repeat
		// the password, and so can the reason (for example `invalid port
		// ":<part of the password>" after host`).
		return nil, errors.New("cubrid: invalid DSN: cannot parse as a URL")
	}

	if u.Scheme != "cubrid" {
		return nil, fmt.Errorf("cubrid: DSN scheme must be 'cubrid', got %q", u.Scheme)
	}

	cfg := defaultConfig()

	if u.Hostname() != "" {
		cfg.host = u.Hostname()
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if err != nil {
			// The port text is not included: with an unescaped "/" in the
			// password, "user:password" is parsed as host and port.
			// url.Parse accepts only digits, so Atoi fails only when the
			// value is out of range.
			var numErr *strconv.NumError
			if errors.As(err, &numErr) {
				err = numErr.Err
			}
			return nil, fmt.Errorf("cubrid: invalid port: %w", err)
		}
		if p < 1 || p > 65535 {
			// Not quoted either, for the same reason: the "port" can be the
			// start of a digit-only password.
			return nil, fmt.Errorf("cubrid: invalid port: %w (must be between 1 and 65535)", strconv.ErrRange)
		}
		cfg.port = p
	}

	// /database → strip leading slash
	if len(u.Path) > 1 {
		cfg.database = u.Path[1:]
	}
	// An "@" after the host means an unescaped "/", "?" or "#" in the
	// password ended the userinfo early: "user:<start of password>" became
	// the host and port, and the rest moved into the path, query or
	// fragment. Dialing that address would put the password in the error.
	if strings.Contains(u.Path, "@") || strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@") {
		return nil, errors.New(`cubrid: invalid DSN: "@" after the host; percent-encode special characters in the password`)
	}

	if u.User != nil {
		cfg.user = u.User.Username()
		cfg.password, _ = u.User.Password()
	}

	// The option values are not included in errors, so that a password
	// pasted into an option by mistake is not logged.
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		// URL.Query silently drops malformed pairs, which can leave a
		// requested timeout at its default or disable TLS.
		return nil, errors.New("cubrid: invalid DSN: malformed options; separate them with & and percent-encode special characters")
	}
	if v := q.Get("autocommit"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("cubrid: invalid autocommit: %w", strconv.ErrSyntax)
		}
		cfg.autoCommit = b
	}
	if v := q.Get("timeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, errors.New("cubrid: invalid timeout: not a duration such as 30s")
		}
		if d < 0 {
			return nil, errors.New("cubrid: invalid timeout: must not be negative")
		}
		cfg.timeout = d
	}
	if v := q.Get("readTimeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, errors.New("cubrid: invalid readTimeout: not a duration such as 30s")
		}
		if d < 0 {
			return nil, errors.New("cubrid: invalid readTimeout: must not be negative")
		}
		cfg.readTimeout = d
	}

	if err := cfg.parseTLSOptions(q); err != nil {
		return nil, err
	}

	if cfg.database == "" {
		return nil, fmt.Errorf("cubrid: database name is required in DSN")
	}
	if err := cfg.setupTLS(); err != nil {
		return nil, err
	}

	return cfg, nil
}
