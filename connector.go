package cubrid

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"time"
)

var (
	_ driver.DriverContext = (*Driver)(nil)
	_ driver.Connector     = (*connector)(nil)
)

// Config holds the connection settings of a DSN as typed fields, for a program
// that has them separately (NewConnector). A password or a database name needs
// no percent-encoding here.
//
// Start from NewConfig, which sets the defaults of the DSN parameters. The
// fields of a zero Config are taken as they are: no autocommit and no timeout,
// and NewConnector rejects its empty host, port 0 and empty database name.
//
// Printing a Config with %v, %+v, %#v or %s, logging it with log/slog and
// encoding it as JSON leave the password out. A Config in an unexported field
// of another struct that is printed with %v or %+v still shows it, and so do
// other encoders, such as gob and XML. Because of the JSON tag, decoding JSON
// into a Config does not set the password either.
type Config struct {
	Host     string // broker host name or IP address, without brackets for IPv6
	Port     int    // broker port, 1 to 65535
	Database string // required
	User     string
	Password string `json:"-"`

	// AutoCommit, Timeout and ReadTimeout are the DSN parameters autocommit,
	// timeout and readTimeout. A duration of 0 means no bound.
	AutoCommit  bool
	Timeout     time.Duration
	ReadTimeout time.Duration

	// TLS requires an encrypted connection to a broker with SSL=ON: the
	// server's certificate chain and name are verified, TLS 1.2 is the lowest
	// version, and there is no fallback to a plain connection.
	TLS bool
	// TLSCA is the path of a PEM file with the CA certificates to trust instead
	// of the system's. NewConnector reads it once.
	TLSCA string
	// TLSServerName is the name or IP address that the certificate must be
	// valid for, when it differs from Host. TLSCA and TLSServerName need TLS.
	TLSServerName string
}

// NewConfig returns a Config with the defaults of the DSN: localhost, port
// 33000, autocommit on, a timeout of 30 seconds and no read timeout. Database
// is empty and must be set.
func NewConfig() Config {
	cfg := defaultConfig()
	return Config{
		Host:        cfg.host,
		Port:        cfg.port,
		AutoCommit:  cfg.autoCommit,
		Timeout:     cfg.timeout,
		ReadTimeout: cfg.readTimeout,
	}
}

// String describes the target without the password.
func (c Config) String() string {
	return fmt.Sprintf("cubrid.Config{Host: %q, Port: %d, Database: %q, User: %q, Password: <hidden>, AutoCommit: %t, Timeout: %s, ReadTimeout: %s, TLS: %t, TLSCA: %q, TLSServerName: %q}",
		c.Host, c.Port, c.Database, c.User, c.AutoCommit, c.Timeout, c.ReadTimeout, c.TLS, c.TLSCA, c.TLSServerName)
}

// GoString is String, for the %#v verb.
func (c Config) GoString() string { return c.String() }

// NewConnector returns a connector for sql.OpenDB. It checks cfg and keeps a
// copy; it does not connect.
func NewConnector(cfg Config) (driver.Connector, error) {
	switch {
	case cfg.Host == "":
		return nil, errors.New("cubrid: host is required in Config")
	case cfg.Port < 1 || cfg.Port > 65535:
		return nil, fmt.Errorf("cubrid: invalid port: %w (must be between 1 and 65535)", strconv.ErrRange)
	case cfg.Database == "":
		return nil, errors.New("cubrid: database name is required in Config")
	case cfg.Timeout < 0:
		return nil, errors.New("cubrid: invalid timeout: must not be negative")
	case cfg.ReadTimeout < 0:
		return nil, errors.New("cubrid: invalid readTimeout: must not be negative")
	}
	parsed := config{
		host:          cfg.Host,
		port:          cfg.Port,
		database:      cfg.Database,
		user:          cfg.User,
		password:      cfg.Password,
		autoCommit:    cfg.AutoCommit,
		timeout:       cfg.Timeout,
		readTimeout:   cfg.ReadTimeout,
		tls:           cfg.TLS,
		tlsCA:         cfg.TLSCA,
		tlsServerName: cfg.TLSServerName,
	}
	if err := parsed.setupTLS(); err != nil {
		return nil, err
	}
	return &connector{cfg: parsed}, nil
}

// OpenConnector implements driver.DriverContext. sql.Open calls it, so an
// invalid DSN is reported by sql.Open and the DSN is parsed once per pool.
func (d *Driver) OpenConnector(dsn string) (driver.Connector, error) {
	cfg, err := parseDSN(dsn)
	if err != nil {
		return nil, err
	}
	return &connector{cfg: *cfg}, nil
}

// connector opens connections with one parsed configuration. cfg is never
// changed, so concurrent Connect calls are safe.
type connector struct {
	cfg config
}

// String describes the target without the password, as Config.String does.
func (cn *connector) String() string {
	return "cubrid.connector{" + Config{
		Host: cn.cfg.host, Port: cn.cfg.port, Database: cn.cfg.database, User: cn.cfg.user,
		AutoCommit: cn.cfg.autoCommit, Timeout: cn.cfg.timeout, ReadTimeout: cn.cfg.readTimeout,
		TLS: cn.cfg.tls, TLSCA: cn.cfg.tlsCA, TLSServerName: cn.cfg.tlsServerName,
	}.String() + "}"
}

// GoString is String, for the %#v verb.
func (cn *connector) GoString() string { return cn.String() }

// Driver implements driver.Connector.
func (*connector) Driver() driver.Driver { return &Driver{} }

// Connect implements driver.Connector. ctx bounds the dial and the handshake
// of this connection, together with the configured timeout, and not the
// connection's later use. If ctx ends first, Connect closes the socket and
// returns ctx's error.
func (cn *connector) Connect(ctx context.Context) (driver.Conn, error) {
	c := &conn{
		host:        cn.cfg.host,
		port:        cn.cfg.port,
		database:    cn.cfg.database,
		user:        cn.cfg.user,
		password:    cn.cfg.password,
		timeout:     cn.cfg.timeout,
		readTimeout: cn.cfg.readTimeout,
		tlsConfig:   cn.cfg.tlsConfig,
		autoCommit:  cn.cfg.autoCommit,

		defaultAutoCommit: cn.cfg.autoCommit,
	}
	if err := c.applyContextDeadline(ctx); err != nil {
		return nil, err
	}
	stopWatch := c.startCancelWatch(ctx)
	err := c.connect()
	stopWatch()
	// Also after a successful handshake: the watcher may have expired the
	// socket just before it was stopped.
	if ctxErr := c.requestErr(); ctxErr != nil {
		err = ctxErr
	}
	c.endRequest()
	if err != nil {
		// A handshake that failed after the CAS accepted the connection (for
		// example, OpenDatabase rejected the credentials) leaves its socket
		// open. No conn is returned, so close it here; otherwise the CAS
		// keeps the session until its own timeout.
		c.retireTransport()
		return nil, err
	}
	return c, nil
}
