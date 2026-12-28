package cubrid

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

var updateSession = flag.Bool("update-session", false,
	"record testdata/sessions/basic.session from the live server (CUBRID_GO_TEST_DSN) before replaying it")

const (
	basicSession = "testdata/sessions/basic.session"
	// replayTable is fixed, because its name is part of the recorded bytes.
	replayTable = "go_test_replay_session"
)

// exchange is one request of a recorded session and the reply to it. Both are
// whole frames: DATA_LENGTH, CAS_INFO and body.
type exchange struct{ request, reply []byte }

func (e exchange) fc() byte { return e.request[SizeDataLength+SizeCASInfo] }

// recordedSession is a session file. The handshake and the OPEN_DATABASE
// request are not in it: they carry the database, user and password.
type recordedSession struct {
	open      []byte     // the framed OPEN_DATABASE reply
	exchanges []exchange // in the order the driver sent them
	results   []string   // what replayWorkload returned while recording
}

// replayWorkload runs the recorded statements and returns what the caller of
// database/sql sees. It uses one connection and only synthetic data.
func replayWorkload(ctx context.Context, db *sql.DB) (results []string, err error) {
	note := func(format string, args ...any) { results = append(results, fmt.Sprintf(format, args...)) }
	insert := "INSERT INTO " + replayTable + " (k, n, s) VALUES (?, ?, ?)"

	// A prepared statement that runs twice on one handle.
	st, err := db.PrepareContext(ctx, insert)
	if err != nil {
		return results, err
	}
	defer func() { _ = st.Close() }()
	for _, row := range [][]any{{1, "12345678901234567890.0001", "it's"}, {2, nil, ""}} {
		res, err := st.ExecContext(ctx, row...)
		if err != nil {
			return results, err
		}
		n, _ := res.RowsAffected()
		note("insert %v: %d row", row[0], n)
	}

	// A server error leaves the connection usable.
	_, err = db.ExecContext(ctx, insert, 1, nil, "again")
	var integrity *IntegrityError
	if !errors.As(err, &integrity) {
		return results, err
	}
	note("duplicate key: %d", integrity.Code)

	// One committed and one rolled back transaction.
	for _, commit := range []bool{true, false} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return results, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+replayTable+" SET s = ? WHERE k = 2", fmt.Sprintf("commit=%v", commit)); err != nil {
			_ = tx.Rollback()
			return results, err
		}
		end := tx.Rollback
		if commit {
			end = tx.Commit
		}
		if err := end(); err != nil {
			return results, err
		}
	}

	// Typed values, and enough rows that the driver has to FETCH.
	rows, err := db.QueryContext(ctx, "SELECT a.k, a.n, a.s, b.i FROM "+replayTable+" a, "+
		"(SELECT LEVEL AS i FROM db_root CONNECT BY LEVEL <= 150) b ORDER BY b.i, a.k")
	if err != nil {
		return results, err
	}
	defer func() { _ = rows.Close() }()
	count := 0
	for rows.Next() {
		var k, i int64
		var n, s sql.NullString
		if err := rows.Scan(&k, &n, &s, &i); err != nil {
			return results, err
		}
		if count++; count <= 2 {
			note("row %d %v %v %d", k, n, s, i)
		}
	}
	if err := rows.Err(); err != nil {
		return results, err
	}
	note("%d rows", count)
	return results, nil
}

// loadSession reads a session file: '#' comments, then "open", "<" and ">"
// lines in hex and "=" lines with the recorded results.
func loadSession(t *testing.T, path string) *recordedSession {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &recordedSession{}
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		kind, text, _ := strings.Cut(lines.Text(), " ")
		if kind == "" || strings.HasPrefix(kind, "#") {
			continue
		}
		if kind == "=" {
			s.results = append(s.results, text)
			continue
		}
		frame, err := hex.DecodeString(text)
		if err != nil || len(frame) < SizeDataLength+SizeCASInfo {
			t.Fatalf("%s: bad %q line: %v", path, kind, err)
		}
		switch kind {
		case "open":
			s.open = frame
		case ">":
			s.exchanges = append(s.exchanges, exchange{request: frame})
		case "<":
			s.exchanges[len(s.exchanges)-1].reply = frame
		default:
			t.Fatalf("%s: unknown line kind %q", path, kind)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if s.open == nil || len(s.exchanges) == 0 || len(s.results) == 0 {
		t.Fatalf("%s is incomplete", path)
	}
	return s
}

func (s *recordedSession) write(path, version string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# A session of replayWorkload (replay_test.go) with CUBRID %s.\n", version)
	b.WriteString("# Synthetic data. The handshake and the OPEN_DATABASE request are not recorded, and the\n" +
		"# broker information and session id in the OPEN_DATABASE reply are cleared.\n" +
		"# To record it again: go test -run '^TestReplayRecordedSession$' . -update-session\n")
	fmt.Fprintf(&b, "open %x\n", s.open)
	for _, e := range s.exchanges {
		fmt.Fprintf(&b, "> %x\n< %x\n", e.request, e.reply)
	}
	for _, r := range s.results {
		fmt.Fprintf(&b, "= %s\n", r)
	}
	if err := os.MkdirAll("testdata/sessions", 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// readFrame reads one frame in either direction.
func readFrame(r io.Reader) ([]byte, error) {
	head := make([]byte, SizeDataLength+SizeCASInfo)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	frame := append(head, make([]byte, binary.BigEndian.Uint32(head))...)
	_, err := io.ReadFull(r, frame[len(head):])
	return frame, err
}

// recordingURL returns the parsed DSN to record with. It accepts the user dba
// only: the server names the owner of a table, which is the login user, in its
// replies, so another account's name would end up in the committed file.
func recordingURL(dsn string) (*url.URL, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, errors.New("CUBRID_GO_TEST_DSN is not a URL")
	}
	if !strings.EqualFold(u.User.Username(), "dba") {
		return nil, errors.New("record the session as the user dba of a disposable server; the file would contain the name of another user")
	}
	return u, nil
}

func TestRecorderRefusesAnotherUser(t *testing.T) {
	for dsn, ok := range map[string]bool{
		defaultIntegrationDSN:                     true,
		"cubrid://alice:s3cret@localhost/testdb":  false,
		"cubrid://localhost/testdb":               false,
		"cubrid://alice:s3cret@local host/testdb": false,
	} {
		_, err := recordingURL(dsn)
		if (err == nil) != ok {
			t.Errorf("recordingURL(%q) error = %v, want accepted = %t", dsn, err, ok)
		}
		if err != nil && (strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "s3cret")) {
			t.Errorf("the error shows the credentials: %v", err)
		}
	}
}

// recordBasicSession runs replayWorkload against the live server through a
// forwarder that keeps the frames of its one connection.
func recordBasicSession(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	u, err := recordingURL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	live := openIntegrationDB(t)
	var version string
	if err := live.QueryRow("SELECT version()").Scan(&version); err != nil {
		t.Fatalf("recording needs a disposable live server: %v", err)
	}
	// A plain CREATE: a table of this name that already exists is not touched.
	if _, err := live.Exec("CREATE TABLE " + replayTable + " (k INT PRIMARY KEY, n NUMERIC(38,4), s VARCHAR(20))"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := live.Exec("DROP TABLE " + replayTable); err != nil {
			t.Errorf("DROP TABLE: %v", err)
		}
	}()

	server := u.Host
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	u.Host = l.Addr().String()

	s := &recordedSession{}
	forwarded := make(chan error, 1)
	go func() { forwarded <- s.forward(l, server) }()
	db, err := sql.Open("cubrid", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	s.results, err = replayWorkload(context.Background(), db)
	_ = db.Close()
	if err != nil {
		t.Fatalf("workload: %v", err)
	}
	if err := <-forwarded; err != nil {
		t.Fatalf("forwarder: %v", err)
	}
	if err := s.write(basicSession, version); err != nil {
		t.Fatal(err)
	}
}

// forward connects one client of l to server and records it until CON_CLOSE.
func (s *recordedSession) forward(l net.Listener, server string) error {
	client, err := l.Accept()
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	cas, err := net.Dial("tcp", server)
	if err != nil {
		return err
	}
	defer func() { _ = cas.Close() }()

	port := make([]byte, 4)
	if _, err := io.CopyN(cas, client, 10); err != nil {
		return err
	}
	if _, err := io.ReadFull(cas, port); err != nil {
		return err
	}
	if !bytes.Equal(port, make([]byte, 4)) {
		return errors.New("the broker redirected to another port, which the recorder does not follow")
	}
	if _, err := client.Write(port); err != nil {
		return err
	}
	if _, err := io.CopyN(cas, client, int64(len(WriteOpenDatabase("", "", "")))); err != nil {
		return err
	}
	if s.open, err = readFrame(cas); err != nil {
		return err
	}
	if _, err := client.Write(s.open); err != nil {
		return err
	}
	// Keep only the response code and the protocol version, which the driver
	// reads; the rest identifies the server process and the session.
	const code, version = SizeDataLength + SizeCASInfo, SizeDataLength + SizeCASInfo + SizeInt + 4
	for i := code; i < len(s.open); i++ {
		if i != version {
			s.open[i] = 0
		}
	}

	for {
		request, err := readFrame(client)
		if err != nil {
			return err
		}
		if _, err := cas.Write(request); err != nil {
			return err
		}
		if request[SizeDataLength+SizeCASInfo] == FuncConClose {
			return nil
		}
		reply, err := readFrame(cas)
		if err != nil {
			return err
		}
		s.exchanges = append(s.exchanges, exchange{request, reply})
		if _, err := client.Write(reply); err != nil {
			return err
		}
	}
}

// sessionReplay answers with the replies of a recorded session. A new
// connection continues where the previous one stopped, as the driver does
// after a reconnect.
type sessionReplay struct {
	*recordedSession
	chunk int // write replies in pieces of this size; 0 writes them whole
	cutAt int // end the connection in the middle of the reply to this exchange; -1 never does

	mu       sync.Mutex
	next     int
	received []byte // function codes, in order, over all connections
	problem  string // the first request that differs from the recording
}

func (r *sessionReplay) serve(nc net.Conn) {
	if r.write(nc, r.open) != nil {
		return
	}
	for {
		frame, err := readFrame(nc)
		if err != nil {
			return
		}
		got := exchange{request: frame}
		if got.fc() == FuncConClose {
			return
		}
		r.mu.Lock()
		i := r.next
		r.received = append(r.received, got.fc())
		// The whole frame is compared, with its length and CAS_INFO. That holds
		// after a reconnect too: the driver builds a request before it probes
		// the connection, so the first one on a new session still has the
		// CAS_INFO of the last recorded reply.
		if i >= len(r.exchanges) || !bytes.Equal(frame, r.exchanges[i].request) {
			if r.problem == "" {
				r.problem = fmt.Sprintf("request %d (function code %d) differs from the recording: %x", i, got.fc(), frame)
			}
			r.mu.Unlock()
			return
		}
		r.next++
		cut := i == r.cutAt
		r.mu.Unlock()

		reply := r.exchanges[i].reply
		if cut {
			_ = r.write(nc, reply[:len(reply)/2])
			return
		}
		if r.write(nc, reply) != nil {
			return
		}
	}
}

func (r *sessionReplay) write(nc net.Conn, b []byte) error {
	size := r.chunk
	if size == 0 {
		size = len(b)
	}
	for len(b) > 0 {
		n := min(size, len(b))
		if _, err := nc.Write(b[:n]); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// replay runs the workload against a fake CAS that replays the session.
func (r *sessionReplay) replay(t *testing.T) ([]string, error) {
	t.Helper()
	f := newFakeCAS(t)
	f.replay = r
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	results, err := replayWorkload(ctx, db)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.problem != "" {
		t.Fatal(r.problem)
	}
	return results, err
}

// find returns the index of the nth exchange (from 1) with function code fc.
func (s *recordedSession) find(t *testing.T, fc byte, nth int) int {
	t.Helper()
	for i, e := range s.exchanges {
		if e.fc() == fc {
			if nth--; nth == 0 {
				return i
			}
		}
	}
	t.Fatalf("the session has too few exchanges with function code %d", fc)
	return -1
}

// TestReplayRecordedSession replays a session recorded from a real server. The
// driver must send the recorded requests and return the recorded results,
// however the replies are split.
func TestReplayRecordedSession(t *testing.T) {
	if *updateSession {
		recordBasicSession(t)
	}
	s := loadSession(t, basicSession)
	for _, fc := range []byte{FuncPrepare, FuncExecute, FuncFetch, FuncEndTran, FuncCheckCas, FuncCloseReqHandle} {
		s.find(t, fc, 1) // the recording is only useful if it has all of them
	}
	for _, chunk := range []int{0, 1, 5, 1000} {
		t.Run(fmt.Sprintf("chunk=%d", chunk), func(t *testing.T) {
			r := &sessionReplay{recordedSession: s, chunk: chunk, cutAt: -1}
			got, err := r.replay(t)
			if err != nil {
				t.Fatalf("workload: %v", err)
			}
			if strings.Join(got, "\n") != strings.Join(s.results, "\n") {
				t.Errorf("results:\n%s\nrecorded:\n%s", strings.Join(got, "\n"), strings.Join(s.results, "\n"))
			}
			if len(r.received) != len(s.exchanges) {
				t.Errorf("%d requests, recorded %d", len(r.received), len(s.exchanges))
			}
		})
	}
}

// TestReplayConnectionLostBeforeSend loses the connection while the driver
// probes it, before the statement is sent. The driver opens a new session and
// sends the statement there, once.
func TestReplayConnectionLostBeforeSend(t *testing.T) {
	s := loadSession(t, basicSession)
	// The probe before the PREPARE of the statement that hits the duplicate
	// key: nothing on the lost session is needed any more.
	probe := -1
	for i := 1; i < len(s.exchanges); i++ {
		if s.exchanges[i].fc() == FuncPrepare && s.exchanges[i-1].fc() == FuncCheckCas {
			probe = i - 1
			break
		}
	}
	if probe < 0 {
		t.Fatal("the session has no probe right before a PREPARE")
	}
	r := &sessionReplay{recordedSession: s, cutAt: probe}
	got, err := r.replay(t)
	if err != nil {
		t.Fatalf("workload: %v", err)
	}
	if strings.Join(got, "\n") != strings.Join(s.results, "\n") {
		t.Errorf("results:\n%s\nrecorded:\n%s", strings.Join(got, "\n"), strings.Join(s.results, "\n"))
	}
	// The replay accepts each recorded request once, in order.
	if r.received[probe] != FuncCheckCas || r.received[probe+1] != FuncPrepare {
		t.Errorf("requests around the lost connection: %v", r.received[probe:probe+2])
	}
}

// TestReplayConnectionLostAfterSend loses the connection in the middle of a
// reply. The statement may have run, so the caller gets an error that says so,
// database/sql gets no reason to retry, and nothing is sent again.
func TestReplayConnectionLostAfterSend(t *testing.T) {
	s := loadSession(t, basicSession)
	for _, c := range []struct {
		name string
		at   int
	}{
		{"EXECUTE of an INSERT", s.find(t, FuncExecute, 2)},
		{"COMMIT after an INSERT", s.find(t, FuncEndTran, 1)},
		{"COMMIT of a transaction", s.find(t, FuncEndTran, 4)},
		{"FETCH", s.find(t, FuncFetch, 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &sessionReplay{recordedSession: s, cutAt: c.at}
			_, err := r.replay(t)
			if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "outcome unknown") {
				t.Fatalf("err = %v, want an error that says the outcome is unknown", err)
			}
			if len(r.received) != c.at+1 {
				t.Errorf("the driver sent %d requests after the lost reply: %v", len(r.received)-c.at-1, r.received[c.at+1:])
			}
		})
	}
}
