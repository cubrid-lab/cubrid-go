package cubrid

import (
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
