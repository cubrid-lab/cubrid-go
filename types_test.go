package cubrid

import (
	"database/sql/driver"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestInterpolateArgsSkipsQuestionMarkInSingleQuotedString(t *testing.T) {
	sql := "SELECT * FROM t WHERE name = '?' AND id = ?"
	got, err := InterpolateArgs(sql, []driver.Value{int64(7)})
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}

	want := "SELECT * FROM t WHERE name = '?' AND id = 7"
	if got != want {
		t.Fatalf("unexpected SQL\nwant: %s\n got: %s", want, got)
	}
}

func TestInterpolateArgsSkipsQuestionMarkInBlockComment(t *testing.T) {
	sql := "SELECT 1 /* ? */ WHERE id = ?"
	got, err := InterpolateArgs(sql, []driver.Value{int64(42)})
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}

	want := "SELECT 1 /* ? */ WHERE id = 42"
	if got != want {
		t.Fatalf("unexpected SQL\nwant: %s\n got: %s", want, got)
	}
}

func TestInterpolateArgsSkipsQuestionMarkInLineComment(t *testing.T) {
	sql := "SELECT 1 -- ? \nWHERE id = ?"
	got, err := InterpolateArgs(sql, []driver.Value{int64(5)})
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}

	want := "SELECT 1 -- ? \nWHERE id = 5"
	if got != want {
		t.Fatalf("unexpected SQL\nwant: %s\n got: %s", want, got)
	}
}

func TestInterpolateArgsHandlesEscapedSingleQuote(t *testing.T) {
	sql := "SELECT * FROM t WHERE name = 'it''s?' AND id = ?"
	got, err := InterpolateArgs(sql, []driver.Value{int64(9)})
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}

	want := "SELECT * FROM t WHERE name = 'it''s?' AND id = 9"
	if got != want {
		t.Fatalf("unexpected SQL\nwant: %s\n got: %s", want, got)
	}
}

func TestInterpolateArgsSkipsQuestionMarkInQuotedIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
		args []driver.Value
		want string
	}{
		{
			name: "bracket identifier",
			sql:  "SELECT [col?name] FROM [tbl?] WHERE id = ?",
			args: []driver.Value{int64(7)},
			want: "SELECT [col?name] FROM [tbl?] WHERE id = 7",
		},
		{
			name: "backtick identifier",
			sql:  "SELECT `col?name` FROM `tbl?` WHERE id = ?",
			args: []driver.Value{int64(8)},
			want: "SELECT `col?name` FROM `tbl?` WHERE id = 8",
		},
		{
			name: "doubled backtick inside identifier",
			sql:  "SELECT `a``?b` FROM t WHERE id = ?",
			args: []driver.Value{int64(9)},
			want: "SELECT `a``?b` FROM t WHERE id = 9",
		},
		{
			name: "double-quoted identifier",
			sql:  `SELECT "a?b", ? FROM t`,
			args: []driver.Value{int64(7)},
			want: `SELECT "a?b", 7 FROM t`,
		},
		{
			name: "doubled double quote inside identifier",
			sql:  `SELECT "a""?b", ? FROM t`,
			args: []driver.Value{int64(8)},
			want: `SELECT "a""?b", 8 FROM t`,
		},
		{
			name: "double-quoted identifier with the only question mark",
			sql:  `SELECT "a?b" FROM t`,
			args: nil,
			want: `SELECT "a?b" FROM t`,
		},
		{
			name: "mixed quoted identifiers string and comments",
			sql:  "SELECT [a?], `b``?`, '?' /* ? */ -- ?\nFROM t WHERE id = ?",
			args: []driver.Value{int64(10)},
			want: "SELECT [a?], `b``?`, '?' /* ? */ -- ?\nFROM t WHERE id = 10",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := InterpolateArgs(tc.sql, tc.args)
			if err != nil {
				t.Fatalf("InterpolateArgs returned error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("unexpected SQL\nwant: %s\n got: %s", tc.want, got)
			}
		})
	}
}

func TestInterpolateArgsDoubleQuotedIdentifierArgCount(t *testing.T) {
	// A question mark inside a double-quoted name is not a marker, so a
	// missing or extra argument for the real marker is still an error and
	// no partial SQL comes back.
	for _, args := range [][]driver.Value{
		nil,
		{int64(7), int64(8)},
	} {
		got, err := InterpolateArgs(`SELECT "a?b", ? FROM t`, args)
		if err == nil {
			t.Fatalf("InterpolateArgs with %d args returned no error, got %q", len(args), got)
		}
		if got != "" {
			t.Fatalf("InterpolateArgs with %d args returned partial SQL %q", len(args), got)
		}
	}
}

func TestInterpolateArgsWithNoPlaceholders(t *testing.T) {
	sql := "SELECT 1"
	got, err := InterpolateArgs(sql, nil)
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}

	if got != sql {
		t.Fatalf("unexpected SQL\nwant: %s\n got: %s", sql, got)
	}
}

func TestInterpolateArgsMultiplePlaceholders(t *testing.T) {
	sql := "SELECT * FROM t WHERE a = ? AND b = ?"
	got, err := InterpolateArgs(sql, []driver.Value{int64(1), "x"})
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}

	want := "SELECT * FROM t WHERE a = 1 AND b = 'x'"
	if got != want {
		t.Fatalf("unexpected SQL\nwant: %s\n got: %s", want, got)
	}
}

func TestFormatValueNormalizesTimeToUTC(t *testing.T) {
	loc := time.FixedZone("KST", 9*60*60)
	input := time.Date(2024, 1, 15, 9, 30, 0, 123000000, loc)

	got, err := FormatValue(input)
	if err != nil {
		t.Fatalf("FormatValue returned error: %v", err)
	}

	want := "DATETIME'2024-01-15 00:30:00.123'"
	if got != want {
		t.Fatalf("unexpected DATETIME literal\nwant: %s\n got: %s", want, got)
	}
}

func TestFormatValueRejectsNonFiniteFloats(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value float64
	}{
		{"NaN", math.NaN()},
		{"positive infinity", math.Inf(1)},
		{"negative infinity", math.Inf(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FormatValue(tc.value)
			var argumentError *ProgrammingError
			if got != "" || !errors.As(err, &argumentError) ||
				!strings.Contains(argumentError.Message, "non-finite float64") {
				t.Fatalf("got (%q, %v), want no SQL literal and an explanatory ProgrammingError", got, err)
			}
		})
	}
}

func TestFormatValuePreservesFiniteFloats(t *testing.T) {
	for _, tc := range []struct {
		value float64
		want  string
	}{
		{3.25, "3.25"},
		{math.Copysign(0, -1), "-0"},
		{1e-200, "1e-200"},
		{1e200, "1e+200"},
	} {
		got, err := FormatValue(tc.value)
		if err != nil || got != tc.want {
			t.Errorf("FormatValue(%g) = (%q, %v), want (%q, nil)", tc.value, got, err, tc.want)
		}
	}
}

func TestInterpolateArgsDoesNotReturnPartialSQLForNonFiniteFloat(t *testing.T) {
	sql := "INSERT INTO t (id, value) VALUES (?, ?)"
	got, err := InterpolateArgs(sql, []driver.Value{int64(1), math.Inf(1)})
	var argumentError *ProgrammingError
	if got != "" || !errors.As(err, &argumentError) {
		t.Fatalf("got (%q, %v), want no SQL and a ProgrammingError", got, err)
	}
}
