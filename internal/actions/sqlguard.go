package actions

import (
	"bufio"
	"bytes"
	"io"
	"regexp"
	"strings"
)

// The SQL guard reads a dump on its way into a database client and refuses
// statements that a dump of one database never needs: anything that reaches
// another database, an account, the server's settings or files, a client-side
// command (a shell, a file read or write), or, for PostgreSQL, a way back to
// the superuser. It hands on a statement only after it has read the whole of
// it, so a refused statement never reaches the client; after a refusal it
// sends one statement that is certain to fail (the load stops, and PostgreSQL's
// single transaction is rolled back) and then the end of input.
//
// It is a second wall, not the first one. The load itself runs in a session
// that can reach only the target database (dbimport.go), which is what stops a
// hostile dump; the guard turns the common hostile shapes into a clear refusal
// before they are sent and covers the client-side commands that a session's
// rights cannot. It follows the clients' own quoting rules (quotes, comments,
// PostgreSQL's dollar quotes, parentheses and BEGIN ... END in psql, the
// DELIMITER command of the mariadb client), refuses the settings that would make
// the server or the client read quotes differently (NO_BACKSLASH_ESCAPES,
// ANSI_QUOTES, standard_conforming_strings off, multibyte client encodings),
// and refuses rather than guesses when something is unusual. A statement that
// builds another one at run time (EXECUTE of a string in PL/pgSQL, PREPARE in
// MariaDB) is not followed: that is what the restricted session is for.

const (
	// guardMaxStatement caps a CREATE or a PostgreSQL INSERT (a routine, trigger or view body is one
	// statement); guardMaxPlain caps any other statement that is not row data.
	// The guard holds a statement three times over and the agent has 64 MiB.
	guardMaxStatement = 4 << 20
	guardMaxPlain     = 1 << 20
	guardMaxDelimiter = 16
)

// dumpRefused is the error a guard ends with.
type dumpRefused struct{ why string }

func (e *dumpRefused) Error() string { return "the dump was refused: " + e.why }

type guardState int

const (
	gNormal guardState = iota
	gSingle
	gDouble
	gBacktick
	gLineComment
	gBlockComment
	gDollar
	gCopyData
)

type sqlGuard struct {
	src    *bufio.Reader
	pg     bool
	db     string // the target database
	definr string // the only DEFINER a MariaDB statement may name (`user`@`localhost`), "" for none

	out   bytes.Buffer // checked bytes, ready to be read
	raw   bytes.Buffer // the statement being read, as it came
	code  bytes.Buffer // the statement outside quotes and comments (literals become '')
	all   bytes.Buffer // the statement outside comments, literal contents included
	pass  bool         // the statement is row data: it is handed on as it is read
	first string       // the statement's first word, upper case

	st        guardState
	escape    bool   // the current single-quoted string takes backslash escapes
	tag       string // the current dollar quote
	depth     int    // nested block comments (PostgreSQL)
	parens    int
	begins    int
	idents    int
	execCmt   int    // inside /*! ... */ (MariaDB): code, not a comment
	delim     string // MariaDB's statement terminator
	lineStart bool
	prev      byte // the previous byte outside quotes

	err  error
	done bool
}

func newSQLGuard(r io.Reader, engine, db, definer string) *sqlGuard {
	return &sqlGuard{src: bufio.NewReaderSize(r, 256<<10), pg: engine == "postgresql", db: db, definr: definer, delim: ";", lineStart: true}
}

// Err says why the guard refused the dump, or nil.
func (g *sqlGuard) Err() error { return g.err }

func (g *sqlGuard) Read(p []byte) (int, error) {
	for g.out.Len() == 0 && !g.done {
		g.step()
	}
	if g.out.Len() > 0 {
		return g.out.Read(p)
	}
	return 0, io.EOF
}

func (g *sqlGuard) refuse(why string) { g.stop(&dumpRefused{why: why}) }

// stop ends the input with a statement that fails, so the client does not
// commit what it has read so far.
func (g *sqlGuard) stop(err error) {
	if g.err != nil {
		return
	}
	g.err = err
	g.raw.Reset()
	g.code.Reset()
	g.all.Reset()
	if g.st == gCopyData && g.pg {
		g.out.WriteString("\n\\.\n")
	}
	// Something that fails on both engines, after whatever was handed on.
	if g.pg {
		g.out.WriteString("\n;\nSELECT 1/0 AS josjis_refused_the_dump;\n")
	} else {
		g.out.WriteString("\n" + g.delim + "\nSELECT josjis_refused_the_dump FROM josjis_refused_the_dump" + g.delim + "\n")
	}
	g.done = true
}

func (g *sqlGuard) emit(b byte) {
	if g.pass {
		g.out.WriteByte(b)
		return
	}
	g.raw.WriteByte(b)
	switch {
	case g.raw.Len() > guardMaxStatement:
		g.refuse("a statement is larger than 4 MiB (MariaDB INSERT rows and PostgreSQL COPY data are streamed and not limited)")
	case g.raw.Len() > guardMaxPlain && g.first != "" && g.first != "CREATE" && g.first != "INSERT":
		g.refuse("a statement that is not a CREATE, an INSERT or row data is larger than 1 MiB")
	}
}

// step reads one byte (or a few, for a lookahead) and moves the state on.
func (g *sqlGuard) step() {
	b, err := g.src.ReadByte()
	if err != nil {
		if err != io.EOF {
			g.stop(err)
			return
		}
		g.finish()
		return
	}
	if g.st == gCopyData {
		g.copyLine(b)
		return
	}
	if g.pass && g.code.Len() > 4096 { // row data: nothing more to check
		g.code.Reset()
		g.all.Reset()
	}
	atLineStart := g.lineStart
	g.lineStart = b == '\n'
	switch g.st {
	case gNormal:
		g.normal(b, atLineStart)
	case gSingle:
		g.emit(b)
		g.all.WriteByte(b)
		switch {
		case g.escape && b == '\\':
			if n, err := g.src.ReadByte(); err == nil {
				g.emit(n)
				g.all.WriteByte(n)
				g.lineStart = n == '\n'
			}
		case b == '\'':
			g.st = gNormal
		}
	case gDouble:
		g.emit(b)
		g.all.WriteByte(b)
		if !g.pg && b == '\\' { // the mariadb client takes backslash escapes in "" too
			if n, err := g.src.ReadByte(); err == nil {
				g.emit(n)
				g.all.WriteByte(n)
				g.lineStart = n == '\n'
			}
		} else if b == '"' {
			g.st = gNormal
		}
	case gBacktick:
		g.emit(b)
		g.code.WriteByte(b)
		g.all.WriteByte(b)
		if b == '`' {
			g.st = gNormal
		}
	case gLineComment:
		g.emit(b)
		if b == '\n' {
			g.st = gNormal
			g.code.WriteByte(' ')
			g.all.WriteByte(' ')
		}
	case gBlockComment:
		g.emit(b)
		if b == '*' && g.peekIs('/') {
			nb, _ := g.src.ReadByte()
			g.emit(nb)
			if g.depth--; g.depth == 0 {
				g.st = gNormal
				g.code.WriteByte(' ')
				g.all.WriteByte(' ')
			}
		} else if g.pg && b == '/' && g.peekIs('*') {
			nb, _ := g.src.ReadByte()
			g.emit(nb)
			g.depth++
		}
	case gDollar:
		g.emit(b)
		g.all.WriteByte(b)
		if b == '$' && g.peekString(g.tag+"$") {
			for range len(g.tag) + 1 {
				nb, _ := g.src.ReadByte()
				g.emit(nb)
				g.all.WriteByte(nb)
			}
			g.st = gNormal
		}
	}
}

func (g *sqlGuard) peekIs(c byte) bool {
	n, err := g.src.Peek(1)
	return err == nil && n[0] == c
}

func (g *sqlGuard) peekString(s string) bool {
	n, err := g.src.Peek(len(s))
	return err == nil && string(n) == s
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// word reads the rest of an identifier or keyword that starts with b.
func (g *sqlGuard) word(b byte) string {
	w := []byte{b}
	for {
		n, err := g.src.Peek(1)
		if err != nil || !identByte(n[0]) || (n[0] == '$' && g.pg) {
			break
		}
		c, _ := g.src.ReadByte()
		w = append(w, c)
		if len(w) > 4096 {
			break
		}
	}
	return string(w)
}

func (g *sqlGuard) normal(b byte, atLineStart bool) {
	// MariaDB's DELIMITER command: a line of its own, at the start of a statement.
	if !g.pg && atLineStart && g.idents == 0 && !g.pass && (b == 'd' || b == 'D') && g.peekFold("elimiter") {
		g.delimiterLine(b)
		return
	}
	if !g.pg && g.isDelim(b) {
		g.endStatement()
		return
	}
	switch {
	case b == ';' && g.pg:
		g.emit(b)
		if g.parens == 0 && g.begins == 0 {
			g.endStatement()
		} else {
			g.code.WriteByte(b)
			g.all.WriteByte(b)
		}
		return
	case b == '\'':
		g.emit(b)
		g.st = gSingle
		g.escape = !g.pg || g.prev == 'E' || g.prev == 'e'
		if g.pg && (g.prev == 'E' || g.prev == 'e') {
			// E'...' only when the E is a word of its own
			s := g.code.Bytes()
			if len(s) >= 2 && identByte(s[len(s)-2]) {
				g.escape = false
			}
		}
		g.code.WriteString("''")
		g.all.WriteByte(b)
		g.prev = '\''
		return
	case b == '"':
		g.emit(b)
		g.st = gDouble
		g.code.WriteString(`""`)
		g.all.WriteByte(b)
		g.prev = '"'
		return
	case b == '`' && !g.pg:
		g.emit(b)
		g.st = gBacktick
		g.code.WriteByte(b)
		g.all.WriteByte(b)
		return
	case b == '#' && !g.pg && g.execCmt == 0:
		g.emit(b)
		g.st = gLineComment
		return
	case b == '-' && g.peekIs('-'):
		if g.pg {
			g.emit(b)
			g.st = gLineComment
			return
		}
		if n, err := g.src.Peek(2); err == nil && (n[1] <= ' ') {
			g.emit(b)
			g.st = gLineComment
			return
		}
	case b == '/' && g.peekIs('*'):
		nb, _ := g.src.ReadByte()
		g.emit(b)
		g.emit(nb)
		if !g.pg {
			if n, err := g.src.Peek(2); err == nil && (n[0] == '!' || (n[0] == 'M' && n[1] == '!')) {
				// /*!40101 ... */ and /*M!100616 ... */ are code for the server.
				c, _ := g.src.ReadByte()
				g.emit(c)
				if c == 'M' {
					c, _ = g.src.ReadByte()
					g.emit(c)
				}
				for {
					d, err := g.src.Peek(1)
					if err != nil || d[0] < '0' || d[0] > '9' {
						break
					}
					c, _ = g.src.ReadByte()
					g.emit(c)
				}
				g.execCmt++
				g.code.WriteByte(' ')
				g.all.WriteByte(' ')
				return
			}
		}
		g.st = gBlockComment
		g.depth = 1
		return
	case b == '*' && !g.pg && g.execCmt > 0 && g.peekIs('/'):
		nb, _ := g.src.ReadByte()
		g.emit(b)
		g.emit(nb)
		g.execCmt--
		g.code.WriteByte(' ')
		g.all.WriteByte(' ')
		return
	case b == '$' && g.pg && !identByte(g.prev):
		if tag, ok := g.dollarTag(); ok {
			g.emit(b)
			for range len(tag) + 1 {
				c, _ := g.src.ReadByte()
				g.emit(c)
			}
			g.st = gDollar
			g.tag = tag
			g.code.WriteString("$$")
			g.all.WriteString(" $" + tag + "$")
			g.prev = '$'
			return
		}
	case b == '\\':
		g.emit(b)
		g.backslash()
		return
	case b == '(':
		g.parens++
	case b == ')':
		if g.parens > 0 {
			g.parens--
		}
	}
	if identByte(b) && !identByte(g.prev) && !(b >= '0' && b <= '9') {
		w := g.word(b)
		for i := 0; i < len(w); i++ {
			g.emit(w[i])
		}
		g.code.WriteString(w)
		g.all.WriteString(w)
		g.prev = w[len(w)-1]
		g.identifier(strings.ToUpper(w))
		return
	}
	g.emit(b)
	g.code.WriteByte(b)
	g.all.WriteByte(b)
	g.prev = b
}

// identifier keeps psql's count of BEGIN ... END in a function body.
func (g *sqlGuard) identifier(w string) {
	g.idents++
	if g.first == "" {
		g.first = w
	}
	if !g.pg {
		// Row data needs no buffering: the rest of an INSERT goes straight through.
		if g.idents == 1 && (w == "INSERT" || w == "REPLACE") {
			g.startPass()
		}
		return
	}
	switch w {
	case "BEGIN", "CASE":
		if g.idents > 1 {
			g.begins++
		}
	case "END":
		if g.begins > 0 {
			g.begins--
		}
	}
}

func (g *sqlGuard) startPass() {
	g.out.Write(g.raw.Bytes())
	g.raw.Reset()
	g.pass = true
}

func (g *sqlGuard) dollarTag() (string, bool) {
	for n := 1; n <= 64; n++ {
		p, err := g.src.Peek(n)
		if err != nil {
			return "", false
		}
		c := p[n-1]
		if c == '$' {
			return string(p[:n-1]), true
		}
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80 || (n > 1 && c >= '0' && c <= '9')) {
			return "", false
		}
	}
	return "", false
}

func (g *sqlGuard) peekFold(s string) bool {
	p, err := g.src.Peek(len(s) + 1)
	if err != nil || !strings.EqualFold(string(p[:len(s)]), s) {
		return false
	}
	return p[len(s)] == ' ' || p[len(s)] == '\t'
}

func (g *sqlGuard) isDelim(b byte) bool {
	if b != g.delim[0] {
		return false
	}
	if len(g.delim) > 1 && !g.peekString(g.delim[1:]) {
		return false
	}
	g.emit(b)
	for range len(g.delim) - 1 {
		c, _ := g.src.ReadByte()
		g.emit(c)
	}
	return true
}

// delimiterLine reads "DELIMITER x" and makes x the terminator.
func (g *sqlGuard) delimiterLine(b byte) {
	line := []byte{b}
	for {
		c, err := g.src.ReadByte()
		if err != nil {
			break
		}
		line = append(line, c)
		if c == '\n' || len(line) > 200 {
			break
		}
	}
	g.lineStart = true
	f := strings.Fields(string(line))
	if len(f) != 2 || !strings.EqualFold(f[0], "delimiter") || len(f[1]) > guardMaxDelimiter || strings.ContainsAny(f[1], "\\'\"`#-/*") {
		g.refuse("an unusual DELIMITER line")
		return
	}
	g.flushRaw()
	g.out.Write(line)
	g.delim = f[1]
}

// backslash: a client command. MariaDB's binary mode turns all of them off
// but \C and DELIMITER; psql runs every one. Only the markers newer dump tools
// write are let through: \- (MariaDB's sandbox) and \restrict / \unrestrict
// (pg_dump's own lock on meta-commands).
func (g *sqlGuard) backslash() {
	n, _ := g.src.Peek(1)
	if !g.pg {
		if len(n) == 1 && n[0] == '-' && g.execCmt > 0 {
			c, _ := g.src.ReadByte()
			g.emit(c)
			return
		}
		g.refuse("a client command (a backslash outside quotes)")
		return
	}
	if g.idents == 0 && strings.TrimSpace(g.code.String()) == "" && g.parens == 0 {
		var cmd []byte
		for {
			c, err := g.src.ReadByte()
			if err != nil || c == '\n' {
				break
			}
			cmd = append(cmd, c)
			if len(cmd) > 200 {
				break
			}
		}
		g.lineStart = true
		f := strings.Fields(string(cmd))
		if len(f) == 2 && (f[0] == "restrict" || f[0] == "unrestrict") && restrictKeyRe.MatchString(f[1]) {
			g.raw.Write(cmd)
			g.raw.WriteByte('\n')
			g.flushRaw()
			return
		}
	}
	g.refuse("a psql meta-command (a backslash outside quotes)")
}

var restrictKeyRe = regexp.MustCompile(`^[A-Za-z0-9]{1,100}$`)

// copyLine hands on one line of COPY data; "\." ends it.
func (g *sqlGuard) copyLine(b byte) {
	line := []byte{b}
	for b != '\n' {
		c, err := g.src.ReadByte()
		if err != nil {
			break
		}
		line = append(line, c)
		b = c
	}
	g.out.Write(line)
	t := strings.TrimRight(string(line), "\r\n")
	if t == `\.` {
		g.st = gNormal
		g.lineStart = true
	}
}

func (g *sqlGuard) flushRaw() {
	g.out.Write(g.raw.Bytes())
	g.raw.Reset()
	g.code.Reset()
	g.all.Reset()
	g.first, g.idents, g.parens, g.begins, g.prev = "", 0, 0, 0, 0
	g.pass = false
}

func (g *sqlGuard) endStatement() {
	if !g.pass {
		if why := g.check(); why != "" {
			g.refuse(why)
			return
		}
	}
	copying := g.pg && copyStdinRe.MatchString(g.code.String())
	g.flushRaw()
	if copying {
		// The rest of this line, then data lines until "\.".
		for {
			c, err := g.src.ReadByte()
			if err != nil {
				return
			}
			g.out.WriteByte(c)
			if c == '\n' {
				break
			}
			if c != ' ' && c != '\t' && c != '\r' {
				g.refuse("text after COPY ... FROM stdin on the same line")
				return
			}
		}
		g.st = gCopyData
		g.lineStart = true
	}
}

func (g *sqlGuard) finish() {
	if g.st != gNormal && g.st != gLineComment && g.st != gCopyData {
		g.refuse("the dump ends inside a quote or a comment")
		return
	}
	if !g.pass && strings.TrimSpace(g.code.String()) != "" {
		if why := g.check(); why != "" {
			g.refuse(why)
			return
		}
	}
	g.flushRaw()
	g.done = true
}

var (
	copyStdinRe = regexp.MustCompile(`(?is)^\s*COPY\b.*\bFROM\s+STDIN\s*$`)
	spaceRe     = regexp.MustCompile(`\s+`)

	// Both engines.
	commonRefused = []*regexp.Regexp{
		regexp.MustCompile(`\b(CREATE|ALTER|DROP|RENAME)\s+(USER|ROLE|GROUP)\b`),
		regexp.MustCompile(`\bSET\s+(DEFAULT\s+)?(SESSION\s+|LOCAL\s+)?ROLE\b`),
		regexp.MustCompile(`\bSHUTDOWN\b`),
	}
	mariaRefused = []*regexp.Regexp{
		regexp.MustCompile(`\b(GRANT|REVOKE)\b`),
		regexp.MustCompile(`\bEXECUTE\s+IMMEDIATE\b`),
		regexp.MustCompile(`\bSET\s+(GLOBAL|PERSIST)\b`),
		regexp.MustCompile(`@@GLOBAL\b`),
		regexp.MustCompile(`\bSET\s+PASSWORD\b`),
		regexp.MustCompile(`\bINTO\s+(OUTFILE|DUMPFILE)\b`),
		regexp.MustCompile(`\bLOAD_FILE\b`),
		regexp.MustCompile(`\bLOAD\s+(DATA|XML|INDEX)\b`),
		regexp.MustCompile(`\b(UN)?INSTALL\s+(PLUGIN|SONAME)\b`),
		regexp.MustCompile(`\bSONAME\b`),
		regexp.MustCompile(`\b(CHANGE|RESET|START|STOP)\s+(MASTER|SLAVE|REPLICA)\b`),
		regexp.MustCompile(`\b(CREATE|ALTER|DROP)\s+SERVER\b`),
		regexp.MustCompile(`\b(DROP|ALTER)\s+(DATABASE|SCHEMA)\b`),
		regexp.MustCompile(`\bBINLOG\b`),
		regexp.MustCompile(`\bSQL_LOG_BIN\b`),
		regexp.MustCompile(`\bPREPARE\b`),
	}
	pgRefused = []*regexp.Regexp{
		regexp.MustCompile(`\b(TO|FROM)\s+PROGRAM\b`),
		regexp.MustCompile(`\bRESET\s+(ROLE|ALL|SESSION)\b`),
		regexp.MustCompile(`\bSESSION\s+AUTHORIZATION\b`),
		regexp.MustCompile(`\bSET_CONFIG\s*\(\s*'\s*(ROLE|SESSION_AUTHORIZATION|STANDARD_CONFORMING_STRINGS|CLIENT_ENCODING)`),
		regexp.MustCompile(`\bOWNER\s+TO\b`),
		regexp.MustCompile(`\bCREATE\s+(OR\s+REPLACE\s+)?(TRUSTED\s+)?(PROCEDURAL\s+)?LANGUAGE\b`),
		regexp.MustCompile(`\bALTER\s+SYSTEM\b`),
		regexp.MustCompile(`\bLO_(IMPORT|EXPORT)\b`),
		regexp.MustCompile(`\bPG_(READ_FILE|READ_BINARY_FILE|LS_DIR|STAT_FILE|FILE_WRITE)\b`),
		regexp.MustCompile(`\bDBLINK`),
		regexp.MustCompile(`\b(CREATE|ALTER)\s+(SERVER|SUBSCRIPTION|PUBLICATION|EVENT\s+TRIGGER|FOREIGN\s+DATA\s+WRAPPER|USER\s+MAPPING)\b`),
		regexp.MustCompile(`\b(CREATE|ALTER|DROP)\s+DATABASE\b`),
		regexp.MustCompile(`\bALTER\s+(DATABASE|ROLE|USER)\b`),
	}
	pgExtensionRe      = regexp.MustCompile(`\bCREATE\s+EXTENSION\s+(IF\s+NOT\s+EXISTS\s+)?"?([A-Z0-9_-]+)"?`)
	pgLanguageRe       = regexp.MustCompile(`\bLANGUAGE\s+"?([A-Z0-9_]+)`)
	pgQuotedLanguageRe = regexp.MustCompile(`\bLANGUAGE\s+'([A-Z0-9_]+)'`)
	pgClientEncodingRe = regexp.MustCompile(`^SET CLIENT_ENCODING (=|TO) '([A-Z0-9_]+)'$`)
	pgStdStringsRe     = regexp.MustCompile(`^SET STANDARD_CONFORMING_STRINGS (=|TO) (ON|'ON')$`)
	mariaUseRe         = regexp.MustCompile("(?i)^USE\\s+`?([A-Za-z0-9_]+)`?$")
	mariaCreateDBRe    = regexp.MustCompile("\\bCREATE\\s+(DATABASE|SCHEMA)\\s+(IF\\s+NOT\\s+EXISTS\\s+)?`?([A-Za-z0-9_]*)`?")
	mariaDefinerRe     = regexp.MustCompile("\\bDEFINER\\s*=\\s*(CURRENT_USER(\\(\\))?|`[^`]*`@`[^`]*`|\\S+)")
	mariaNamesRe       = regexp.MustCompile("\\b(SET\\s+NAMES|SET\\s+CHARACTER\\s+SET|SET\\s+CHARSET|CHARACTER_SET_CLIENT\\s*=|CHARACTER_SET_CONNECTION\\s*=)\\s*'?`?([A-Z0-9_]*)")
)

// Extensions PostgreSQL itself marks trusted (a database owner may create them)
// and that do not reach files, the network or other databases.
var pgTrustedExtensions = map[string]bool{
	"PLPGSQL": true, "PGCRYPTO": true, "UUID-OSSP": true, "CITEXT": true, "HSTORE": true, "PG_TRGM": true,
	"BTREE_GIN": true, "BTREE_GIST": true, "UNACCENT": true, "FUZZYSTRMATCH": true, "TABLEFUNC": true,
	"INTARRAY": true, "LTREE": true, "CUBE": true, "EARTHDISTANCE": true, "ISN": true, "SEG": true,
	"TCN": true, "TSM_SYSTEM_ROWS": true, "TSM_SYSTEM_TIME": true, "DICT_INT": true, "BLOOM": true,
}

var pgSafeLanguages = map[string]bool{"SQL": true, "PLPGSQL": true, "INTERNAL": false, "C": false}

var singleByteEncodings = map[string]bool{
	"UTF8": true, "UTF-8": true, "SQL_ASCII": true, "LATIN1": true, "LATIN2": true, "LATIN3": true, "LATIN4": true,
	"LATIN5": true, "LATIN6": true, "LATIN7": true, "LATIN8": true, "LATIN9": true, "LATIN10": true,
	"WIN1250": true, "WIN1251": true, "WIN1252": true, "WIN1253": true, "WIN1254": true, "WIN1257": true,
	// MariaDB names
	"UTF8MB4": true, "UTF8MB3": true, "BINARY": true, "ASCII": true,
}

// check returns why the statement just read is refused, or "".
func (g *sqlGuard) check() string {
	code := strings.TrimSpace(spaceRe.ReplaceAllString(strings.ToUpper(g.code.String()), " "))
	all := strings.ToUpper(g.all.String())
	if code == "" {
		return ""
	}
	for _, re := range commonRefused {
		if re.MatchString(code) || re.MatchString(all) {
			return "it changes accounts or rights (" + re.FindString(code+" "+all) + ")"
		}
	}
	if g.pg {
		return g.checkPG(code, all)
	}
	return g.checkMaria(code, all)
}

func (g *sqlGuard) checkPG(code, all string) string {
	for _, re := range pgRefused {
		if m := re.FindString(all); m != "" {
			return "it holds " + strings.ToLower(m) + ", which a dump of one database never needs"
		}
	}
	if strings.Contains(all, "STANDARD_CONFORMING_STRINGS") && !pgStdStringsRe.MatchString(code) && !pgStdStringsRe.MatchString(strings.TrimSpace(spaceRe.ReplaceAllString(all, " "))) {
		return "it changes standard_conforming_strings"
	}
	if strings.Contains(all, "CLIENT_ENCODING") {
		m := pgClientEncodingRe.FindStringSubmatch(strings.TrimSpace(spaceRe.ReplaceAllString(all, " ")))
		if m == nil || !singleByteEncodings[m[2]] {
			return "it sets a client encoding the guard does not read"
		}
	}
	if strings.HasPrefix(code, "COPY ") && !copyStdinRe.MatchString(code) {
		return "a COPY that is not FROM stdin"
	}
	if strings.HasPrefix(code, "LOAD ") || code == "LOAD" {
		return "it loads a library"
	}
	for _, m := range pgExtensionRe.FindAllStringSubmatch(all, -1) {
		if !pgTrustedExtensions[m[2]] {
			return "it creates the extension " + strings.ToLower(m[2]) + ", which is not on the list of trusted extensions"
		}
	}
	langs := pgLanguageRe.FindAllStringSubmatch(code, -1)
	langs = append(langs, pgQuotedLanguageRe.FindAllStringSubmatch(all, -1)...)
	for _, m := range langs {
		if !pgSafeLanguages[m[1]] {
			return "a function in the language " + strings.ToLower(m[1])
		}
	}
	return ""
}

func (g *sqlGuard) checkMaria(code, all string) string {
	for _, re := range mariaRefused {
		if m := re.FindString(code); m != "" {
			return "it holds " + m + ", which a dump of one database never needs"
		}
	}
	if strings.Contains(code, "SQL_MODE") && (strings.Contains(all, "ANSI") || strings.Contains(all, "NO_BACKSLASH_ESCAPES")) {
		return "it changes how quotes are read (sql_mode)"
	}
	for _, m := range mariaNamesRe.FindAllStringSubmatch(all, -1) {
		if m[2] == "" { // a saved @variable
			continue
		}
		if !singleByteEncodings[m[2]] && !strings.HasPrefix(m[2], "UTF8") && !strings.HasPrefix(m[2], "LATIN") {
			return "it sets the client character set " + strings.ToLower(m[2])
		}
	}
	if g.first == "USE" {
		m := mariaUseRe.FindStringSubmatch(strings.TrimSpace(g.code.String()))
		if m == nil || m[1] != g.db {
			return "it switches to another database"
		}
	}
	for _, m := range mariaCreateDBRe.FindAllStringSubmatch(strings.ToUpper(g.code.String()), -1) {
		if !strings.EqualFold(m[3], g.db) {
			return "it creates another database"
		}
	}
	for _, m := range mariaDefinerRe.FindAllStringSubmatch(g.code.String(), -1) {
		d := m[1]
		if strings.HasPrefix(strings.ToUpper(d), "CURRENT_USER") {
			continue
		}
		if g.definr == "" || d != g.definr {
			return "a view, trigger or routine runs as " + d + "; a load signs in as an account of the target database only, which can create objects that run as itself and nobody else"
		}
	}
	return ""
}
