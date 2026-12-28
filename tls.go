package cubrid

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// magicStringTLS opens the client hello in place of MagicString to ask the
// broker for a TLS connection.
const magicStringTLS = "CUBRS"

// writeClientInfoExchangeTLS is WriteClientInfoExchange for a TLS connection.
func writeClientInfoExchangeTLS() []byte {
	buf := WriteClientInfoExchange()
	copy(buf, magicStringTLS)
	return buf
}

// Broker codes for a client hello whose transport (plain or TLS) does not match
// the broker's SSL setting: CAS_ER_SSL_TYPE_NOT_ALLOWED in the older numbering,
// which brokers use for this driver, and in the current one.
const (
	brokerErrSSLMismatchOld = -1103
	brokerErrSSLMismatch    = -10103
)

// brokerRejection describes a negative broker answer to the client hello.
func (c *conn) brokerRejection(code int) error {
	msg := "broker rejected connection"
	if code == brokerErrSSLMismatchOld || code == brokerErrSSLMismatch {
		if c.tlsConfig != nil {
			msg += ": tls=true, but the broker accepts only plain connections (SSL=OFF in cubrid_broker.conf)"
		} else {
			msg += ": the broker accepts only TLS connections (SSL=ON in cubrid_broker.conf); set tls=true"
		}
	}
	return &OperationalError{CubridError{Code: code, Message: msg}}
}

// parseTLSOptions reads the DSN options whose names start with "tls" into cfg
// and refuses the names that other drivers use for TLS.
// Anything it does not understand is an error, also where another option would
// be ignored: the caller asked for TLS in some form, and ignoring that would
// send the password in plain text. Errors contain no option value and no
// unknown name, as for the other options.
func (cfg *config) parseTLSOptions(rawQuery string) error {
	q, err := url.ParseQuery(rawQuery)
	if err != nil && (strings.Contains(strings.ToLower(rawQuery), "tls") || strings.Contains(strings.ToLower(rawQuery), "ssl")) {
		// ParseQuery leaves out the pairs it cannot parse, for example all of
		// "timeout=5s;tls=true".
		return errors.New("cubrid: invalid DSN: malformed options; separate them with & and percent-encode special characters")
	}
	for key, values := range q {
		name := strings.ToLower(key)
		if strings.HasPrefix(name, "ssl") || name == "usessl" {
			// The names of the JDBC driver, for example.
			return errors.New("cubrid: unknown TLS option in the DSN: this driver uses tls=true, tlsCA and tlsServerName")
		}
		if !strings.HasPrefix(name, "tls") {
			continue
		}
		if key != "tls" && key != "tlsCA" && key != "tlsServerName" {
			return errors.New("cubrid: unknown tls option in the DSN: use tls, tlsCA and tlsServerName, spelled exactly so")
		}
		if len(values) > 1 {
			return fmt.Errorf("cubrid: invalid %s: given more than once", key)
		}
		if values[0] == "" {
			return fmt.Errorf("cubrid: invalid %s: empty value", key)
		}
	}
	if v := q.Get("tls"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("cubrid: invalid tls: %w (use true or false)", strconv.ErrSyntax)
		}
		cfg.tls = b
	}
	cfg.tlsCA = q.Get("tlsCA")
	cfg.tlsServerName = q.Get("tlsServerName")
	return nil
}

// setupTLS checks the TLS settings and builds cfg.tlsConfig, which stays nil
// without TLS. The CA file is read here, once: every connection of a pool,
// and every reconnect, trusts the same roots.
func (cfg *config) setupTLS() error {
	if !cfg.tls {
		if cfg.tlsCA != "" || cfg.tlsServerName != "" {
			return errors.New("cubrid: tlsCA and tlsServerName need tls=true")
		}
		return nil
	}
	tc := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: cfg.host,
	}
	if cfg.tlsServerName != "" {
		tc.ServerName = cfg.tlsServerName
	}
	if cfg.tlsCA != "" {
		pem, err := os.ReadFile(cfg.tlsCA)
		if err != nil {
			// Without the path: it is an option value.
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
			}
			return fmt.Errorf("cubrid: invalid tlsCA: cannot read the file: %w", err)
		}
		tc.RootCAs = x509.NewCertPool()
		if !tc.RootCAs.AppendCertsFromPEM(pem) {
			return errors.New("cubrid: invalid tlsCA: the file has no PEM certificate")
		}
	}
	cfg.tlsConfig = tc
	return nil
}

// startTLS runs the TLS handshake on the installed socket, which the server at
// addr has agreed to use for the CAS session, and installs the encrypted
// connection in its place. The socket's deadline and the cancel watcher bound
// the handshake as they bound the rest of connect. After an error the caller
// retires the connection, which closes the socket.
func (c *conn) startTLS(ctx context.Context, addr string) error {
	tc := tls.Client(c.socket, c.tlsConfig)
	if err := tc.HandshakeContext(ctx); err != nil {
		msg := "TLS handshake with " + addr
		var notTLS tls.RecordHeaderError
		var op *net.OpError // a reset arrives as a failed read
		reset := errors.As(err, &op) && op.Op == "read" && !op.Timeout() && !errors.Is(err, net.ErrClosed)
		if errors.Is(err, io.EOF) || reset || errors.As(err, &notTLS) {
			msg += ": the server did not start TLS; its CAS log has the cause, such as an expired or unreadable certificate"
		}
		return fmt.Errorf("%w: %w", &OperationalError{CubridError{Code: -1, Message: msg}}, err)
	}
	c.setSocket(tc)
	return nil
}

// closeNow closes s at once. Closing a tls.Conn first sends a closing alert,
// which can wait seconds for a peer that no longer reads; a connection that is
// given up does not wait for that, as a plain one does not.
func closeNow(s net.Conn) {
	if tc, ok := s.(*tls.Conn); ok {
		s = tc.NetConn()
	}
	_ = s.Close()
}
