package cubrid

import "strings"

// severalStatementsError refuses a text that would lose work if it were prepared.
//
// PREPARE compiles only the first statement of a text, and EXECUTE runs only
// that one. The replies cannot be used to notice it: the reply to PREPARE does
// not say how many statements the text holds, and the reply to EXECUTE comes
// when the first one has already run. So the driver reads the text itself,
// before it sends anything. Each call makes a new error, because its fields are
// exported and a caller may change them.
func severalStatementsError() error {
	return &ProgrammingError{CubridError{Code: -1, Message: severalStatementsMessage}}
}

const severalStatementsMessage = "the text holds more than one statement, and nothing was executed: with arguments, or in a prepared " +
	"statement, CUBRID would run only the first one; run each statement in a call of its own"

// holdsSeveralStatements reports whether sql certainly holds more than one
// statement. If the driver cannot tell, the answer is false and the server gets
// the text: to refuse a text that works is worse than to miss a rare one.
//
// Where a string with a backslash before a quote ends depends on parameters of
// the session. The driver does not ask for them here, so both ways to read such
// a text must find a second statement.
func holdsSeveralStatements(sql string) bool {
	if !strings.Contains(sql, ";") || !scanSeveralStatements(sql, false) {
		return false
	}
	if strings.Contains(sql, `\'`) || strings.Contains(sql, `\"`) {
		return scanSeveralStatements(sql, true)
	}
	return true
}

func scanSeveralStatements(sql string, escapes bool) bool {
	s := sqlScanner{sql: sql, escapes: escapes}
	tok := s.next()
	for tok.kind == ';' {
		tok = s.next()
	}
	if startsBody(tok, s) {
		return false
	}
	for depth := 0; tok.kind != tokenEnd; tok = s.next() {
		switch tok.kind {
		case '(':
			depth++
		case ')':
			depth--
		case ';':
			for tok.kind == ';' {
				tok = s.next()
			}
			return depth == 0 && !s.unclear && startsStatement(tok)
		}
	}
	return false
}

// startsBody reports whether first begins a statement that can hold others,
// separated by semicolons: CREATE of a stored procedure and the like, or a
// block. s stands after first.
func startsBody(first sqlToken, s sqlScanner) bool {
	if first.is("BEGIN") || first.is("DECLARE") {
		return true
	}
	if !first.is("CREATE") {
		return false
	}
	tok := s.next()
	if tok.is("OR") {
		s.next() // REPLACE
		tok = s.next()
	}
	return tok.is("PROCEDURE") || tok.is("FUNCTION") || tok.is("TRIGGER") || tok.is("PACKAGE")
}

// startsStatement reports whether tok, the first token after a semicolon, can
// begin a statement. Anything else, such as a no-break space, which the scanner
// takes for a part of a word, is left to the server.
func startsStatement(tok sqlToken) bool {
	if tok.kind == '(' {
		return true
	}
	return tok.kind == tokenWord && (tok.text[0] >= 'a' && tok.text[0] <= 'z' || tok.text[0] >= 'A' && tok.text[0] <= 'Z')
}
