package cubrid

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Live tests for the failure cases of the verification matrix in
// docs/DRIVER_CONTRACT.md, section 5. The connection goes through a forwarder
// on this machine, which loses a request or a reply, or ends the connection, at
// a chosen point. A second pool, which connects directly, shows what the server
// kept.

// loss is what the forwarder does with one request.
type loss int

const (
	deliver     loss = iota
	loseReply        // the server runs the request, and its reply does not reach the driver
	loseRequest      // the driver has sent the request, and it does not reach the server
)

// lossyForwarder passes the frames of each connection between the driver and
// the server until the armed request arrives.
type lossyForwarder struct {
	l      net.Listener
	server string

	mu       sync.Mutex
	fcs      []byte // the armed function codes; the first request with one of them is hit
	loss     loss
	armed    bool
	hit      bool
	executed int // requests that run SQL, since the forwarder was armed
	sessions int
	problem  error
	open     []net.Conn
}

// openThroughForwarder returns a pool whose connections go through a
// lossyForwarder.
func openThroughForwarder(t *testing.T) (*lossyForwarder, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("CUBRID_GO_TEST_DSN is not a URL")
	}
	if u.Query().Get("tls") == "true" {
		t.Skip("the forwarder reads the frames, so it needs a plain connection")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &lossyForwarder{l: l, server: u.Host}
	if u.Port() == "" {
		f.server = net.JoinHostPort(u.Hostname(), "33000")
	}
	u.Host = l.Addr().String()
	db, err := sql.Open("cubrid", u.String())
	if err != nil {
		t.Fatal(err)
	}
	go f.accept()
	t.Cleanup(func() {
		_ = db.Close()
		_ = l.Close()
		f.disconnect()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.problem != nil {
			t.Errorf("forwarder: %v", f.problem)
		}
	})
	return f, db
}

func (f *lossyForwarder) accept() {
	for {
		client, err := f.l.Accept()
		if err != nil {
			return
		}
		cas, err := net.Dial("tcp", f.server)
		if err != nil {
			f.fail(err)
			_ = client.Close()
			continue
		}
		f.mu.Lock()
		f.sessions++
		f.open = append(f.open, client, cas)
		f.mu.Unlock()
		go func() {
			defer func() { _, _ = client.Close(), cas.Close() }()
			f.forward(client, cas)
		}()
	}
}

func (f *lossyForwarder) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.problem = err
}

func (f *lossyForwarder) forward(client, cas net.Conn) {
	// The handshake: 10 bytes, a 4-byte port and OPEN_DATABASE, which has a
	// fixed size and no CAS_INFO in its request.
	port := make([]byte, 4)
	if _, err := io.CopyN(cas, client, 10); err != nil {
		return
	}
	if _, err := io.ReadFull(cas, port); err != nil {
		return
	}
	if string(port) != "\x00\x00\x00\x00" {
		f.fail(errors.New("the broker redirected to another port, which the forwarder does not follow"))
		return
	}
	if _, err := client.Write(port); err != nil {
		return
	}
	if _, err := io.CopyN(cas, client, int64(len(WriteOpenDatabase("", "", "")))); err != nil {
		return
	}
	for {
		reply, err := readFrame(cas)
		if err != nil {
			return
		}
		if _, err := client.Write(reply); err != nil {
			return
		}
		request, err := readFrame(client)
		if err != nil {
			return
		}
		what := f.decide(request[SizeDataLength+SizeCASInfo])
		if what == loseRequest {
			return
		}
		if _, err := cas.Write(request); err != nil {
			return
		}
		if what == loseReply {
			_, _ = readFrame(cas) // so that the server has finished
			return
		}
	}
}

func (f *lossyForwarder) decide(fc byte) loss {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return deliver
	}
	if fc == FuncExecute || fc == FuncPrepareAndExecute {
		f.executed++
	}
	if f.hit || bytes.IndexByte(f.fcs, fc) < 0 {
		return deliver
	}
	f.hit = true
	return f.loss
}

// arm makes the forwarder lose the next request with one of these function
// codes, or its reply.
func (f *lossyForwarder) arm(what loss, fcs ...byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed, f.hit, f.executed, f.loss, f.fcs = true, false, 0, what, fcs
}

// disarm returns whether the armed request arrived, and how many requests that
// run SQL arrived since arm.
func (f *lossyForwarder) disarm() (hit bool, executed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = false
	return f.hit, f.executed
}

func (f *lossyForwarder) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions
}

// disconnect ends every connection in both directions.
func (f *lossyForwarder) disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.open {
		_ = c.Close()
	}
	f.open = nil
}

// checkUnknownOutcome fails the test unless err says that nobody knows whether
// the request was executed. database/sql runs a statement again after
// driver.ErrBadConn, so the error must not be that one.
func checkUnknownOutcome(t *testing.T, err error) {
	t.Helper()
	var operational *OperationalError
	if !errors.As(err, &operational) || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("error %v (%T), want an *OperationalError that says that the outcome is unknown", err, err)
	}
}

// checkFinalState checks the rows of table when no transaction that changed it
// is open any more. An uncommitted row cannot be seen, so reading the table
// alone would also succeed before a wrong commit. Creating an index waits for
// the end of these transactions: the server needs a moment to notice that a
// connection has ended, or first finishes the statement that it runs.
func checkFinalState(t *testing.T, observer *sql.DB, table, want string) {
	t.Helper()
	if err := within(t, 20*time.Second, "CREATE INDEX", func() error {
		_, err := observer.Exec("CREATE INDEX i_final ON " + table + " (id)")
		return err
	}); err != nil {
		t.Fatalf("wait for the other transactions: %v", err)
	}
	if state := tableState(t, observer, table); state != want {
		t.Errorf("another session sees %q, want %q", state, want)
	}
}

// TestLostInsertIntegration loses the reply to an INSERT, or the INSERT itself.
// The driver cannot tell the two apart. It must say so and must not send the
// INSERT again: the table then has the row once or not at all.
func TestLostInsertIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	observer := openIntegrationDB(t)
	for name, tc := range map[string]struct {
		loss loss
		want string
	}{"reply lost": {loseReply, "1:7"}, "request lost": {loseRequest, ""}} {
		for way := range execWays {
			t.Run(name+", "+way, func(t *testing.T) {
				// No key, so that a second INSERT would show as a second row.
				table := newOwnedTable(t, observer, "lostinsert", "id INT, v INT")
				f, db := openThroughForwarder(t)
				db.SetMaxOpenConns(1)
				insert := "INSERT INTO " + table + " VALUES (?, ?)"
				run := func() error { _, err := execWays[way](db, insert, 1, 7); return err }
				if way == "prepared" {
					st, err := db.Prepare(insert)
					if err != nil {
						t.Fatal(err)
					}
					defer st.Close()
					run = func() error { _, err := st.Exec(1, 7); return err }
				}
				if err := db.Ping(); err != nil {
					t.Fatal(err)
				}
				f.arm(tc.loss, FuncExecute, FuncPrepareAndExecute)
				err := within(t, 10*time.Second, "Exec", run)
				if hit, executed := f.disarm(); !hit || executed != 1 {
					t.Errorf("the INSERT reached the forwarder: %t, %d times, want once", hit, executed)
				}
				checkUnknownOutcome(t, err)
				checkFinalState(t, observer, table, tc.want)
				// The pool goes on with another session.
				if state := tableState(t, db, table); state != tc.want {
					t.Errorf("the same pool reads %q, want %q", state, tc.want)
				}
			})
		}
	}
}

// TestLostCommitIntegration loses the reply to a COMMIT, or the COMMIT itself.
// Commit must return an error in both cases, although the server has committed
// in the first one.
func TestLostCommitIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	observer := openIntegrationDB(t)
	for name, tc := range map[string]struct {
		loss loss
		want string
	}{"reply lost": {loseReply, "1:7 2:8"}, "request lost": {loseRequest, ""}} {
		t.Run(name, func(t *testing.T) {
			table := newOwnedTable(t, observer, "lostcommit", "id INT, v INT")
			f, db := openThroughForwarder(t)
			db.SetMaxOpenConns(1)
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			for id := 1; id <= 2; id++ {
				if _, err := tx.Exec("INSERT INTO "+table+" VALUES (?, ?)", id, id+6); err != nil {
					t.Fatal(err)
				}
			}
			f.arm(tc.loss, FuncEndTran)
			err = within(t, 10*time.Second, "Commit", tx.Commit)
			if hit, executed := f.disarm(); !hit || executed != 0 {
				t.Errorf("the COMMIT reached the forwarder: %t, and %d statements after it, want none", hit, executed)
			}
			checkUnknownOutcome(t, err)
			checkFinalState(t, observer, table, tc.want)
			if state := tableState(t, db, table); state != tc.want {
				t.Errorf("the same pool reads %q, want %q", state, tc.want)
			}
		})
	}
}

// checkLostTransaction ends the connection of a transaction with end. The next
// statement and Commit must fail, nothing of the transaction may be kept, and
// the pool must work again.
func checkLostTransaction(t *testing.T, db *sql.DB, end func()) {
	t.Helper()
	observer := openIntegrationDB(t)
	table := newOwnedTable(t, observer, "losttx", "id INT, v INT")
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	insert := "INSERT INTO " + table + " VALUES (?, ?)"
	if _, err := tx.Exec(insert, 1, 7); err != nil {
		t.Fatal(err)
	}
	end()
	err = within(t, 10*time.Second, "Exec", func() error { _, err := tx.Exec(insert, 2, 8); return err })
	if err == nil {
		t.Error("the statement after the loss succeeded")
	}
	t.Logf("the statement after the loss: %v (%T)", err, err)
	err = within(t, 10*time.Second, "Commit", tx.Commit)
	if err == nil {
		t.Error("Commit succeeded, but the server has lost the first INSERT")
	}
	t.Logf("Commit: %v (%T)", err, err)

	// The pool recovers. After the broker has lost its processes, it needs a
	// moment to start new ones.
	for limit := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if _, err = db.Exec(insert, 3, 9); err == nil {
			break
		}
		if time.Now().After(limit) {
			t.Fatalf("the pool does not recover: %v", err)
		}
	}
	fresh := openIntegrationDB(t)
	checkFinalState(t, fresh, table, "3:9")
}

// TestConnectionLostInTransactionIntegration ends the network connection inside
// a transaction.
func TestConnectionLostInTransactionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	f, db := openThroughForwarder(t)
	checkLostTransaction(t, db, f.disconnect)
}

// TestContextEndsWhileServerWorksIntegration ends the context while the server
// runs a statement. The call returns the error of the context at once, and the
// session, whose reply may still arrive, is not used again.
func TestContextEndsWhileServerWorksIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	const slow = "SELECT SLEEP(3) + ? FROM db_root"
	query := func(ctx context.Context, q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	}, args ...any) error {
		text := slow
		if len(args) == 0 {
			text = strings.Replace(slow, "?", "0", 1)
		}
		rows, err := q.QueryContext(ctx, text, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	}
	ways := map[string]func(ctx context.Context, db *sql.DB, st *sql.Stmt) error{
		"text":      func(ctx context.Context, db *sql.DB, _ *sql.Stmt) error { return query(ctx, db) },
		"arguments": func(ctx context.Context, db *sql.DB, _ *sql.Stmt) error { return query(ctx, db, 0) },
		"exec": func(ctx context.Context, db *sql.DB, _ *sql.Stmt) error {
			_, err := db.ExecContext(ctx, slow, 0)
			return err
		},
		"prepared": func(ctx context.Context, _ *sql.DB, st *sql.Stmt) error {
			rows, err := st.QueryContext(ctx, 0)
			if err == nil {
				rows.Close()
			}
			return err
		},
	}
	for name, run := range ways {
		for _, cancel := range []bool{false, true} {
			run, cancel := run, cancel // for the parallel subtests, before Go 1.22
			t.Run(fmt.Sprintf("%s, cancel=%t", name, cancel), func(t *testing.T) {
				t.Parallel()
				f, db := openThroughForwarder(t)
				db.SetMaxOpenConns(1)
				st, err := db.Prepare(slow)
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				ctx, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
				want := context.DeadlineExceeded
				if cancel {
					ctx, stop = context.WithCancel(context.Background())
					want = context.Canceled
					time.AfterFunc(300*time.Millisecond, stop)
				}
				defer stop()
				start := time.Now()
				if err := run(ctx, db, st); !errors.Is(err, want) {
					t.Errorf("error %v, want %v", err, want)
				}
				if spent := time.Since(start); spent > 2*time.Second {
					t.Errorf("returned after %v, want about 300 ms", spent)
				}
				// A reply of the old statement would be read here.
				var got int
				if err := db.QueryRow("SELECT ? + 0", 42).Scan(&got); err != nil || got != 42 {
					t.Errorf("the next query: %d, %v; want 42", got, err)
				}
				if n := f.sessionCount(); n != 2 {
					t.Errorf("%d sessions, want 2: one that was given up and a new one", n)
				}
			})
		}
	}
	t.Run("in a transaction", func(t *testing.T) {
		t.Parallel()
		_, db := openThroughForwarder(t)
		observer := openIntegrationDB(t)
		table := newOwnedTable(t, observer, "cancel", "id INT, v INT")
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec("INSERT INTO " + table + " VALUES (1, 7)"); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer stop()
		if err := query(ctx, tx, 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error %v, want %v", err, context.DeadlineExceeded)
		}
		if err := tx.Commit(); err == nil {
			t.Error("Commit succeeded on a session that was given up")
		}
		checkFinalState(t, observer, table, "")
	})
}

// brokerContainer returns the Docker container that runs the test server. The
// tests that end its processes run only when CUBRID_GO_TEST_CONTAINER names it;
// see CONTRIBUTING.md. CI does not run them.
func brokerContainer(t *testing.T) (run func(script string)) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping broker failure test in short mode")
	}
	name := os.Getenv("CUBRID_GO_TEST_CONTAINER")
	if name == "" {
		t.Skip("CUBRID_GO_TEST_CONTAINER is not set")
	}
	return func(script string) {
		out, err := exec.Command("docker", "exec", "-u", "cubrid", name, "bash", "-lc", script).CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v\n%s", script, err, out)
		}
	}
}

// TestLiveCASKilledInTransaction kills the server process of a transaction, and
// the idle ones with it.
func TestLiveCASKilledInTransaction(t *testing.T) {
	inContainer := brokerContainer(t)
	checkLostTransaction(t, openIntegrationDB(t), func() {
		inContainer(`n=0
for p in /proc/[0-9]*; do
  case "$(tr '\0' ' ' < $p/cmdline 2>/dev/null)" in broker1_cub_cas_*) kill -9 ${p#/proc/} && n=$((n+1));; esac
done
[ $n -gt 0 ]`)
	})
}

// TestLiveBrokerRestart restarts the broker while goroutines write and read. A
// reported success must be true, a write may not appear twice, and a
// transaction is kept as a whole or not at all.
func TestLiveBrokerRestart(t *testing.T) {
	inContainer := brokerContainer(t)
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(8)
	table := newOwnedTable(t, openIntegrationDB(t), "restart", "id INT, v INT")
	insert := "INSERT INTO " + table + " VALUES (?, ?)"

	var (
		next    atomic.Int64
		stop    atomic.Bool
		mu      sync.Mutex
		outcome = map[int64]error{} // even ids: one INSERT; odd ids: a transaction with two
		failed  = map[string]int{}
		after   int // writes that succeeded after the restart
		wg      sync.WaitGroup
	)
	var restarted atomic.Bool
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				id := next.Add(1)
				err := func() error {
					if id%2 == 0 {
						_, err := db.Exec(insert, id, 0)
						return err
					}
					tx, err := db.Begin()
					if err != nil {
						return err
					}
					defer tx.Rollback()
					for v := 0; v < 2; v++ {
						if _, err := tx.Exec(insert, id, v); err != nil {
							return err
						}
					}
					return tx.Commit()
				}()
				var got int64
				readErr := db.QueryRow("SELECT ? + 0", id).Scan(&got)
				if readErr == nil && got != id {
					t.Errorf("SELECT %d returned %d", id, got)
				}
				mu.Lock()
				outcome[id] = err
				for _, e := range []error{err, readErr} {
					if e == nil {
						continue
					}
					failed[fmt.Sprintf("%T", e)]++
					// Not executed, unknown outcome, or no connection: the
					// errors that the driver contract names.
					var operational *OperationalError
					var network net.Error
					if !errors.Is(e, driver.ErrBadConn) && !errors.As(e, &operational) && !errors.As(e, &network) && !errors.Is(e, io.EOF) {
						t.Errorf("unexpected error %v (%T)", e, e)
					}
				}
				if err == nil && restarted.Load() {
					after++
				}
				mu.Unlock()
				if err != nil {
					time.Sleep(20 * time.Millisecond)
				}
			}
		}()
	}
	time.Sleep(time.Second)
	inContainer("cubrid broker restart")
	restarted.Store(true)
	time.Sleep(3 * time.Second)
	stop.Store(true)
	wg.Wait()

	stored := map[int64][2]int{}
	rows, err := openIntegrationDB(t).Query("SELECT id, v FROM " + table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var v int
		if err := rows.Scan(&id, &v); err != nil {
			t.Fatal(err)
		}
		if _, ok := outcome[id]; !ok || v < 0 || v > 1 {
			t.Fatalf("unexpected stored row (%d, %d)", id, v)
		}
		counts := stored[id]
		counts[v]++
		stored[id] = counts
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	succeeded := 0
	for id, err := range outcome {
		if err == nil {
			succeeded++
		}
		if !restartWriteMatches(id, stored[id], err) {
			t.Errorf("write %d with error %v: counts for v=0 and v=1 are %v", id, err, stored[id])
		}
	}
	t.Logf("%d writes, %d succeeded, %d of them after the restart; errors by type: %v", len(outcome), succeeded, after, failed)
	if succeeded == len(outcome) {
		t.Error("no write failed, so the restart did not hit one")
	}
	if after == 0 {
		t.Error("no write succeeded after the restart")
	}
}

// An even id writes only v=0. An odd id writes v=0 and v=1 atomically.
// A lost reply allows the entire write to be absent, never a partial write.
func restartWriteMatches(id int64, rows [2]int, err error) bool {
	return rows == [2]int{1, int(id % 2)} || (err != nil && rows == [2]int{})
}

// Never run the Docker command here, even if the short-mode guard regresses.
func TestBrokerContainerShortMode(t *testing.T) {
	if !testing.Short() {
		return
	}
	t.Setenv("CUBRID_GO_TEST_CONTAINER", "unused")
	t.Run("skip before Docker", func(t *testing.T) {
		brokerContainer(t)
		t.Fatal("short mode allowed broker failure tests")
	})
}

func TestRestartWriteMatches(t *testing.T) {
	for _, tc := range []struct {
		id   int64
		rows [2]int
		err  error
		want bool
	}{
		{2, [2]int{1, 0}, nil, true},
		{2, [2]int{0, 1}, nil, false},
		{1, [2]int{1, 1}, nil, true},
		{1, [2]int{2, 0}, nil, false},
		{1, [2]int{0, 2}, io.EOF, false},
		{1, [2]int{1, 0}, io.EOF, false},
		{1, [2]int{}, nil, false},
		{1, [2]int{}, io.EOF, true},
		{1, [2]int{1, 1}, io.EOF, true},
	} {
		if got := restartWriteMatches(tc.id, tc.rows, tc.err); got != tc.want {
			t.Errorf("write %d, counts %v, error %v: got %v, want %v", tc.id, tc.rows, tc.err, got, tc.want)
		}
	}
}
