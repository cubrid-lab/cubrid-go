package cubrid

import (
	"context"
	"errors"
	"testing"
)

// When the server answers EXECUTE with its statement-pooling error, the driver
// prepares again and executes once more. That is only safe if the failed
// attempt did not already consume serial values, which the rollback of a
// statement does not give back. This forces the error by altering each table
// the prepared INSERT uses, and reads the serial after the refused attempt.
func TestIntegrationStmtPoolingErrorDoesNotConsumeSerial(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	serialValue := func() int {
		t.Helper()
		var v int
		if err := db.QueryRowContext(ctx, "SELECT go_pool_serial.CURRENT_VALUE").Scan(&v); err != nil {
			t.Fatalf("current value: %v", err)
		}
		return v
	}
	for _, altered := range []string{"go_pool_dst", "go_pool_src"} {
		attempt := func(t *testing.T) error {
			cleanup := func() {
				_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS go_pool_dst")
				_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS go_pool_src")
				_, _ = db.ExecContext(ctx, "DROP SERIAL IF EXISTS go_pool_serial")
			}
			cleanup()
			defer cleanup()
			exec("CREATE SERIAL go_pool_serial START WITH 1 NOCACHE")
			exec("CREATE TABLE go_pool_src (a INT)")
			exec("INSERT INTO go_pool_src VALUES (1), (2), (3)")
			exec("CREATE TABLE go_pool_dst (id INT)")

			sc, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sc.Close() }()
			const insert = "INSERT INTO go_pool_dst (id) SELECT go_pool_serial.NEXT_VALUE FROM go_pool_src"
			return sc.Raw(func(dc any) error {
				c := dc.(*conn)
				prepared, err := c.Prepare(insert)
				if err != nil {
					return err
				}
				defer func() { _ = prepared.Close() }()
				st := prepared.(*stmt)
				if _, err := st.ExecContext(ctx, nil); err != nil {
					return err
				}
				exec("ALTER TABLE " + altered + " ADD COLUMN extra INT")
				before := serialValue()

				// One raw EXECUTE, without the driver's retry.
				c.mu.Lock()
				binds, err := encodeBindArgs(nil)
				if err != nil {
					c.mu.Unlock()
					return err
				}
				resp, err := c.sendAndRecvHandle(st.generation,
					writeExecute(st.queryHandle, st.stmtType, binds, c.autoCommit, c.casInfo))
				c.mu.Unlock()
				if err != nil {
					return err
				}
				if !isStmtPoolingReply(resp) {
					t.Fatalf("altering %s did not produce the statement-pooling error; reply: %x", altered, resp)
				}
				if after := serialValue(); after != before {
					t.Fatalf("the refused EXECUTE consumed serial values: %d -> %d", before, after)
				}

				// The driver's own path: refused, prepared again, run once.
				if _, err := st.ExecContext(ctx, nil); err != nil {
					return err
				}
				if after := serialValue(); after != before+3 {
					t.Fatalf("serial after the retried insert = %d, want %d", after, before+3)
				}
				return nil
			})
		}
		t.Run(altered, func(t *testing.T) {
			// The server may replace its process between two requests, for
			// example when it uses too much memory. The driver then opens a new
			// session and refuses to send the old handle, so start again.
			err := attempt(t)
			for i := 0; i < 2 && errors.Is(err, errStaleHandle); i++ {
				t.Logf("start again: %v", err)
				err = attempt(t)
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
