package cubrid

import (
	"strings"
	"testing"
)

func TestParseDSN_PortRange(t *testing.T) {
	const secret = "s3cr3t-pass"

	tests := []struct {
		name             string
		dsn              string
		wantPort         int
		wantErrSubstr    string
		allowSecretInErr bool
	}{
		{
			name:     "explicit port 1 accepted",
			dsn:      "cubrid://dba@localhost:1/testdb",
			wantPort: 1,
		},
		{
			name:     "explicit default port 33000 accepted",
			dsn:      "cubrid://dba@localhost:33000/testdb",
			wantPort: 33000,
		},
		{
			name:     "explicit port 65535 accepted",
			dsn:      "cubrid://dba@localhost:65535/testdb",
			wantPort: 65535,
		},
		{
			name:     "omitted port keeps default 33000",
			dsn:      "cubrid://dba@localhost/testdb",
			wantPort: 33000,
		},
		{
			name:          "port 0 rejected without leaking password",
			dsn:           "cubrid://dba:" + secret + "@localhost:0/testdb",
			wantErrSubstr: "port",
		},
		{
			name:          "port 65536 rejected without leaking password",
			dsn:           "cubrid://dba:" + secret + "@localhost:65536/testdb",
			wantErrSubstr: "port",
		},
		{
			name:          "nonnumeric port still rejected",
			dsn:           "cubrid://dba:" + secret + "@localhost:abc/testdb",
			wantErrSubstr: "invalid",
			// url.Parse fails before our port check and may echo the raw DSN;
			// credential-safe wording applies to the new numeric range errors.
			allowSecretInErr: true,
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
				if !tt.allowSecretInErr && strings.Contains(err.Error(), secret) {
					t.Fatalf("parseDSN(%q) error %q leaked credentials", tt.dsn, err.Error())
				}
				if cfg != nil {
					t.Fatalf("parseDSN(%q) cfg = %#v, want nil on error", tt.dsn, cfg)
				}
				return
			}

			if err != nil {
				t.Fatalf("parseDSN(%q) unexpected error: %v", tt.dsn, err)
			}
			if cfg.port != tt.wantPort {
				t.Errorf("port = %d, want %d", cfg.port, tt.wantPort)
			}
			if cfg.host != "localhost" {
				t.Errorf("host = %q, want %q", cfg.host, "localhost")
			}
			if cfg.database != "testdb" {
				t.Errorf("database = %q, want %q", cfg.database, "testdb")
			}
		})
	}
}
