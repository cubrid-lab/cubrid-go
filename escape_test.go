package cubrid

import (
	"database/sql/driver"
	"errors"
	"testing"
)

// ─── Pure escaping logic ────────────────────────────────────────────────────

func TestEscapeStringLiteralModeLeavesBackslashUntouched(t *testing.T) {
	// no_backslash_escapes=yes (CUBRID default): a backslash is an ordinary
	// character; only the single quote is doubled.
	got, err := escapeString(`C:\temp\a'b`, stringEscapeModeLiteralBackslash)
	if err != nil {
		t.Fatalf("escapeString returned error: %v", err)
	}
	want := `C:\temp\a''b`
	if got != want {
		t.Fatalf("literal-mode escaping\nwant: %q\n got: %q", want, got)
	}
}

func TestEscapeStringBackslashModeDoublesBackslash(t *testing.T) {
	// Backslash-escape mode: backslash and quote are both special, and CR/LF
	// are backslash-escaped.
	got, err := escapeString("a\\b'c\r\n", stringEscapeModeBackslashEscapes)
	if err != nil {
		t.Fatalf("escapeString returned error: %v", err)
	}
	want := "a\\\\b''c\\\r\\\n"
	if got != want {
		t.Fatalf("escape-mode escaping\nwant: %q\n got: %q", want, got)
	}
}

func TestEscapeStringRejectsNullByte(t *testing.T) {
	_, err := escapeString("a\x00b", stringEscapeModeLiteralBackslash)
	if err == nil {
		t.Fatalf("expected error for null byte")
	}
	var progErr *ProgrammingError
	if !errors.As(err, &progErr) {
		t.Fatalf("expected *ProgrammingError, got %T: %v", err, err)
	}
}

func TestEscapeStringRejectsCtrlZ(t *testing.T) {
	_, err := escapeString("a\x1ab", stringEscapeModeBackslashEscapes)
	if err == nil {
		t.Fatalf("expected error for Ctrl-Z byte")
	}
	var progErr *ProgrammingError
	if !errors.As(err, &progErr) {
		t.Fatalf("expected *ProgrammingError, got %T: %v", err, err)
	}
}

func TestEscapeStringUnknownModeIsRejected(t *testing.T) {
	_, err := escapeString("safe", stringEscapeModeUnknown)
	if err == nil {
		t.Fatalf("expected error when escaping with unknown mode")
	}
}

func TestFormatValueWithModeQuotesString(t *testing.T) {
	got, err := formatValueWithMode(`a\b`, stringEscapeModeLiteralBackslash)
	if err != nil {
		t.Fatalf("formatValueWithMode returned error: %v", err)
	}
	if got != `'a\b'` {
		t.Fatalf("unexpected literal: %q", got)
	}

	got, err = formatValueWithMode(`a\b`, stringEscapeModeBackslashEscapes)
	if err != nil {
		t.Fatalf("formatValueWithMode returned error: %v", err)
	}
	if got != `'a\\b'` {
		t.Fatalf("unexpected literal: %q", got)
	}
}

func TestInterpolateArgsDefaultsToLiteralBackslashMode(t *testing.T) {
	// The conn-less InterpolateArgs (used by GORM Explain) must default to the
	// CUBRID-default literal-backslash mode, i.e. NOT double backslashes.
	got, err := InterpolateArgs("UPDATE t SET p = ?", []driver.Value{`C:\x`})
	if err != nil {
		t.Fatalf("InterpolateArgs returned error: %v", err)
	}
	if got != `UPDATE t SET p = 'C:\x'` {
		t.Fatalf("unexpected SQL: %q", got)
	}
}
