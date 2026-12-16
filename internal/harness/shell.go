package harness

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// A command line read as the shell reads it (ADR 0148, decision 9,
// condition 3): a rule on a command is held on every simple command of a
// line, so the line is parsed (lists, pipes, subshells, groups, the
// compound commands, substitutions of every kind, redirections, here
// documents), and what cannot be parsed is refused by whoever asked. The
// shell is bash, the image's; nothing is expanded, so a word whose value
// the shell would work out (a parameter, a substitution, a pattern, braces)
// is Dynamic and its value is not known here.

// ShellWord is one word of a simple command.
type ShellWord struct {
	// Text is the word's value with its quoting taken off, where the word
	// is not Dynamic; where it is, only the part before what the shell
	// would work out.
	Text string
	// Dynamic: the shell works out the word's value (and it may come out as
	// no word, or as several).
	Dynamic bool
	// raw is the word as it is written on the line.
	raw string
}

// ShellRedir is a redirection to or from a file.
type ShellRedir struct {
	// Write: the file is written (>, >>, >|, &>, <> too); else read (<).
	Write  bool
	Target ShellWord
}

// ShellCommand is one simple command: its words after the assignments
// before them, and its redirections to files.
type ShellCommand struct {
	Words  []ShellWord
	Redirs []ShellRedir
	// input is what the line itself gives the command on standard input.
	input *shellInput
	// Assigned: NAME=value stands before the command's words, or is the
	// whole of it (a restricted entry's hold refuses it: ADR 0148, slice
	// C4).
	Assigned bool
}

// shellInput is the text of a command's here documents and here strings,
// as written: a shell that reads its script there runs it.
type shellInput struct {
	texts []string
	// unknown: a here string whose word the shell works out.
	unknown bool
	// expands: a here document whose end word is not quoted has a $ or a
	// backquote in its body, which the shell works out.
	expands bool
}

// Input is what the line itself gives the command on standard input: the
// bodies of its here documents and its here strings whose words are plain.
func (c ShellCommand) Input() []string {
	if c.input == nil {
		return nil
	}
	return c.input.texts
}

// shellMaxLine and shellMaxDepth bound what is parsed: a longer line, or a
// deeper nesting, is refused.
const (
	shellMaxLine  = 1 << 18
	shellMaxDepth = 40
)

// ParseShell gives every simple command of a line: those in lists, pipes,
// subshells, groups, compound commands, functions' bodies, and in
// substitutions wherever they stand (a word, a quoted string, an
// assignment, a redirection's target, a here document). An error means the
// line cannot be read here, which is not to say bash could not.
func ParseShell(line string) ([]ShellCommand, error) {
	return parseShell(line, false)
}

// parseShell is ParseShell; posix: as a shell that is not bash reads the
// line where the two differ in what runs ([[ a command's name, (( two
// brackets).
func parseShell(line string, posix bool) ([]ShellCommand, error) {
	cmds, _, err := parseShellShapes(line, posix)
	return cmds, err
}

// parseShellShapes is parseShell, and the shapes in the line that run a
// command more often than it is written or set a variable other than by
// NAME=value: a loop (for, select, while, until), a function, an
// arithmetic command (( )), a [[ ]] test (whose arithmetic assigns), and
// a case (whose word and patterns no command holds).
// A restricted entry's hold refuses each (ADR 0148, slice C4); a deny
// rule's has no need to.
func parseShellShapes(line string, posix bool) ([]ShellCommand, []string, error) {
	if len(line) > shellMaxLine {
		return nil, nil, errors.New("the line is too long to parse")
	}
	if strings.ContainsRune(line, 0) {
		return nil, nil, errors.New("a NUL in the line")
	}
	p := &shellParser{posix: posix}
	if err := p.parse(line, 0); err != nil {
		return nil, nil, err
	}
	return p.cmds, p.shapes, nil
}

type shellTok struct {
	kind   int // tokEOF, tokWord, tokOp, tokNewline
	op     string
	word   ShellWord
	plain  bool // a word with no quoting and nothing dynamic: may be a reserved word
	assign bool // a word that reads as NAME=... or NAME+=...
}

const (
	tokEOF = iota
	tokWord
	tokOp
	tokNewline
)

type shellHeredoc struct {
	delim  string
	strip  bool // <<-
	quoted bool
	into   *shellInput // the command's, where the body is kept
	depth  int         // how deep in brackets it was asked for
}

type shellParser struct {
	src   []rune
	pos   int
	depth int
	// posix: read as a shell that is not bash reads it (dash, as /bin/sh
	// is here): [[ is a command's name and (( two brackets.
	posix bool
	cmds  []ShellCommand
	// peeked is a token read and not yet taken.
	peeked *shellTok
	// heredocs wait for the next newline, where their bodies stand.
	heredocs []shellHeredoc
	// shapes: see parseShellShapes.
	shapes []string
	// opEnd is where the last operator read ends (an opening $(, <( or >(
	// too): a line carried on right there is joined to it by the shells.
	opEnd int
}

// parse reads a whole script, its commands added to the parser's.
func (p *shellParser) parse(src string, depth int) error {
	sub := &shellParser{src: []rune(src), depth: depth, posix: p.posix, opEnd: -1}
	if depth > shellMaxDepth {
		return errors.New("nested too deep to parse")
	}
	if err := sub.list(ctxTop); err != nil {
		return err
	}
	if len(sub.heredocs) > 0 {
		// A here document with no body: bash takes the end of input.
		sub.heredocs = nil
	}
	p.cmds = append(p.cmds, sub.cmds...)
	p.shapes = append(p.shapes, sub.shapes...)
	return nil
}

const (
	ctxTop   = iota
	ctxParen // ends at )
	ctxCase  // ends at ;; ;& ;;& or esac
)

func (p *shellParser) eof() bool { return p.pos >= len(p.src) }

func (p *shellParser) at(s string) bool {
	r := []rune(s)
	if p.pos+len(r) > len(p.src) {
		return false
	}
	return string(p.src[p.pos:p.pos+len(r)]) == s
}

func (p *shellParser) peek() (*shellTok, error) {
	if p.peeked == nil {
		t, err := p.lex()
		if err != nil {
			return nil, err
		}
		p.peeked = &t
	}
	return p.peeked, nil
}

func (p *shellParser) next() (shellTok, error) {
	if p.peeked != nil {
		t := *p.peeked
		p.peeked = nil
		return t, nil
	}
	return p.lex()
}

var shellOps = []string{
	"<<<", "<<-", "&>>", ";;&", "<<", ">>", "<&", ">&", "<>", ">|", "&>", "&&", "||", ";;", ";&", "|&",
	"<", ">", "|", "&", ";", "(", ")",
}

var shellFd = regexp.MustCompile(`^([0-9]+-?|-)$`)

func isRedirOp(op string) bool {
	switch op {
	case "<<<", "<<-", "&>>", "<<", ">>", "<&", ">&", "<>", ">|", "&>", "<", ">":
		return true
	}
	return false
}

// errCarriedOnOperator: bash and dash take a line carried on out before
// they read an operator, so one written next to an operator may lengthen it
// (<<\ and -E on the next line is <<-E, (\ and ( is ((), and one between a
// number and a redirection makes the number its descriptor. The hold does
// not model that: a line carried on with an operator on one side and no
// blank on the other is refused (ADR 0148, decision 9, C4's second hard
// review).
var errCarriedOnOperator = errors.New("a line carried on (a backslash at a line's end) right next to an operator, with no blank on its other side, is not parsed: put a blank before the backslash")

// isOperatorChar: a character that begins or lengthens an operator.
func isOperatorChar(c rune) bool { return strings.ContainsRune("|&;()<>", c) }

// lex reads the next token.
func (p *shellParser) lex() (shellTok, error) {
	// afterOp: right after an operator, with nothing between; carried: a
	// line carried on there.
	afterOp, carried := p.pos == p.opEnd, false
	for !p.eof() {
		c := p.src[p.pos]
		// A carriage return is an ordinary character to bash, and so here.
		if c == ' ' || c == '\t' {
			afterOp, carried = false, false
			p.pos++
			continue
		}
		if c == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
			carried = carried || afterOp
			p.pos += 2
			continue
		}
		break
	}
	if carried && !p.eof() && p.src[p.pos] != '\n' {
		return shellTok{}, errCarriedOnOperator
	}
	if p.eof() {
		return shellTok{kind: tokEOF}, nil
	}
	c := p.src[p.pos]
	if c == '#' {
		for !p.eof() && p.src[p.pos] != '\n' {
			p.pos++
		}
		return p.lex()
	}
	if c == '\n' {
		p.pos++
		if err := p.heredocBodies(); err != nil {
			return shellTok{}, err
		}
		return shellTok{kind: tokNewline}, nil
	}
	// A process substitution is a word.
	if !(p.at("<(") || p.at(">(")) {
		for _, op := range shellOps {
			// &> and &>> are bash's; to dash they are & and then > (a
			// command in the background, and a new one).
			if p.posix && (op == "&>" || op == "&>>") {
				continue
			}
			if p.at(op) {
				p.pos += len(op)
				p.opEnd = p.pos
				return shellTok{kind: tokOp, op: op}, nil
			}
		}
	}
	return p.word()
}

func isShellMeta(c rune) bool {
	switch c {
	case ' ', '\t', '\n', '|', '&', ';', '(', ')', '<', '>':
		return true
	}
	return false
}

func isNameStart(c rune) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isNameChar(c rune) bool { return isNameStart(c) || (c >= '0' && c <= '9') }

// word reads one word, running every substitution in it through the parser.
func (p *shellParser) word() (shellTok, error) {
	var b strings.Builder
	t := shellTok{kind: tokWord, plain: true}
	dyn := func() {
		if !t.word.Dynamic {
			t.word.Dynamic = true
			t.word.Text = b.String()
		}
		t.plain = false
	}
	start := p.pos
	for !p.eof() {
		c := p.src[p.pos]
		if (c == '<' || c == '>') && p.pos+1 < len(p.src) && p.src[p.pos+1] == '(' {
			// <(list) and >(list)
			p.pos += 2
			p.opEnd = p.pos
			if err := p.nested(ctxParen); err != nil {
				return t, err
			}
			dyn()
			continue
		}
		if isShellMeta(c) {
			break
		}
		switch c {
		case '\\':
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				// A line carried on: bash takes it out before it reads the
				// word, and before an operator, which it may then join.
				p.pos += 2
				n := p.pos
				for n+1 < len(p.src) && p.src[n] == '\\' && p.src[n+1] == '\n' {
					n += 2
				}
				if n < len(p.src) && isOperatorChar(p.src[n]) {
					return t, errCarriedOnOperator
				}
				continue
			}
			t.plain = false
			p.pos++
			if p.eof() {
				b.WriteRune('\\')
				break
			}
			b.WriteRune(p.src[p.pos])
			p.pos++
		case '\'':
			t.plain = false
			p.pos++
			for {
				if p.eof() {
					return t, errors.New("a quote ' is not closed")
				}
				if p.src[p.pos] == '\'' {
					p.pos++
					break
				}
				b.WriteRune(p.src[p.pos])
				p.pos++
			}
		case '"':
			t.plain = false
			p.pos++
			d, err := p.dquote(&b, dyn)
			if err != nil {
				return t, err
			}
			if d {
				dyn()
			}
		case '$':
			d, err := p.dollar(&b, false)
			if err != nil {
				return t, err
			}
			if d {
				dyn()
			}
		case '`':
			p.pos++
			if err := p.backtick(); err != nil {
				return t, err
			}
			dyn()
		case '*', '?', '[':
			// [ and [[ alone are commands' names.
			if c == '[' && p.pos == start {
				n := 1
				if p.at("[[") {
					n = 2
				}
				if p.pos+n >= len(p.src) || isShellMeta(p.src[p.pos+n]) {
					b.WriteString(strings.Repeat("[", n))
					p.pos += n
					continue
				}
			}
			// A pattern: the shell puts file names in its place.
			dyn()
			b.WriteRune(c)
			p.pos++
		case '{':
			// Braces expand to several words where they hold a comma or
			// a range ({a,b}, {1..3}); {} and {x} are themselves.
			if p.braceExpands() {
				dyn()
			}
			b.WriteRune(c)
			p.pos++
		case '~':
			// ~ and ~/x are the home's, said as written; ~name is not known.
			if p.pos == start && p.pos+1 < len(p.src) && !isShellMeta(p.src[p.pos+1]) && p.src[p.pos+1] != '/' {
				dyn()
			}
			b.WriteRune(c)
			p.pos++
		default:
			b.WriteRune(c)
			p.pos++
		}
	}
	if !t.word.Dynamic {
		t.word.Text = b.String()
	}
	t.word.raw = string(p.src[start:p.pos])
	// NAME=... and NAME+=... (the name unquoted) is an assignment where
	// one may stand; NAME=( ... ) is an array's, read to its closing bracket.
	// Read with its lines carried on taken out, as the shells read it.
	raw := []rune(strings.ReplaceAll(t.word.raw, "\\\n", ""))
	if len(raw) > 0 && isNameStart(raw[0]) {
		i := 1
		for i < len(raw) && isNameChar(raw[i]) {
			i++
		}
		if i < len(raw) && raw[i] == '[' {
			// NAME[index]=: the index may hold anything; taken as an
			// assignment only where it closes before the =.
			for i < len(raw) && raw[i] != ']' {
				i++
			}
			if i < len(raw) {
				i++
			}
		}
		if i < len(raw) && raw[i] == '+' {
			i++
		}
		if i < len(raw) && raw[i] == '=' {
			t.assign = true
			if i == len(raw)-1 && p.at("(") {
				p.pos++
				for {
					if p.eof() {
						return t, errors.New("an array's bracket is not closed")
					}
					tok, err := p.lex()
					if err != nil {
						return t, err
					}
					if tok.kind == tokOp && tok.op == ")" {
						break
					}
					if tok.kind == tokOp {
						return t, fmt.Errorf("%s in an array's words", tok.op)
					}
				}
				t.word.Dynamic = true
				if !p.eof() && !isShellMeta(p.src[p.pos]) && p.src[p.pos] != '\n' {
					// Text right after the bracket is the same word to bash.
					if _, err := p.word(); err != nil {
						return t, err
					}
				}
			}
		}
	}
	// A number right before a redirection is its descriptor, and {name}
	// there asks the shell for one.
	if !p.eof() && (p.src[p.pos] == '<' || p.src[p.pos] == '>') && len(raw) > 0 {
		digits := true
		for _, r := range raw {
			digits = digits && r >= '0' && r <= '9'
		}
		if digits {
			// dash takes one digit for a descriptor, bash a number an int
			// holds (and a word past it): more than one digit is refused
			// rather than read either way.
			if len(raw) > 1 {
				return t, errors.New("a number of more than one digit right before a redirection is not parsed: the shells differ on whether it is a descriptor")
			}
			return p.lex()
		}
		if raw[0] == '{' && raw[len(raw)-1] == '}' {
			return t, errors.New("a redirection that names its descriptor ({name}>) is not parsed")
		}
	}
	return t, nil
}

// braceExpands says whether the { the parser stands at begins a brace
// expansion: a closing } in the same word with a comma or a range before
// it. What it cannot tell at a glance (a quote, a $ inside) it takes for one.
func (p *shellParser) braceExpands() bool {
	depth := 0
	found := false
	for i := p.pos; i < len(p.src); i++ {
		c := p.src[i]
		switch {
		case isShellMeta(c):
			return false
		case c == '\'' || c == '"' || c == '$' || c == '`' || c == '\\':
			return true
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return found
			}
		case c == ',' && depth >= 1:
			found = true
		case c == '.' && depth >= 1 && i+1 < len(p.src) && p.src[i+1] == '.':
			found = true
		}
	}
	return false
}

// dquote reads a double-quoted string after its opening quote, and says
// whether the shell works any of it out.
func (p *shellParser) dquote(b *strings.Builder, first func()) (bool, error) {
	dynamic := false
	for {
		if p.eof() {
			return dynamic, errors.New(`a quote " is not closed`)
		}
		c := p.src[p.pos]
		switch c {
		case '"':
			p.pos++
			return dynamic, nil
		case '\\':
			p.pos++
			if p.eof() {
				return dynamic, errors.New(`a quote " is not closed`)
			}
			n := p.src[p.pos]
			switch n {
			case '$', '`', '"', '\\':
				b.WriteRune(n)
			case '\n':
			default:
				b.WriteRune('\\')
				b.WriteRune(n)
			}
			p.pos++
		case '$':
			d, err := p.dollar(b, true)
			if err != nil {
				return dynamic, err
			}
			if d && first != nil {
				first()
			}
			dynamic = dynamic || d
		case '`':
			p.pos++
			if err := p.backtick(); err != nil {
				return dynamic, err
			}
			if first != nil {
				first()
			}
			dynamic = true
		default:
			b.WriteRune(c)
			p.pos++
		}
	}
}

// dollar reads what a $ begins, and says whether the shell works it out (a
// $ alone is itself).
func (p *shellParser) dollar(b *strings.Builder, quoted bool) (bool, error) {
	p.pos++ // the $
	// A line carried on right after it: bash takes that out before it
	// reads what the $ begins.
	for p.at("\\\n") {
		p.pos += 2
	}
	if p.eof() {
		b.WriteRune('$')
		return false, nil
	}
	c := p.src[p.pos]
	switch {
	case c == '(' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '(':
		// $(( arithmetic )): nothing runs in it unless it holds a
		// substitution, which is not parsed there.
		p.pos += 2
		return true, p.arith()
	case c == '(':
		p.pos++
		p.opEnd = p.pos
		return true, p.nested(ctxParen)
	case c == '{':
		p.pos++
		return true, p.param()
	case c == '[':
		return true, errors.New("the old arithmetic $[ ] is not parsed: say $(( ))")
	case c == '\'' && !quoted:
		// $'...': its escapes are not worked out here.
		p.pos++
		for {
			if p.eof() {
				return true, errors.New("a quote $' is not closed")
			}
			if p.src[p.pos] == '\\' {
				p.pos += 2
				continue
			}
			if p.src[p.pos] == '\'' {
				p.pos++
				return true, nil
			}
			p.pos++
		}
	case c == '"' && !quoted:
		p.pos++
		var skip strings.Builder
		_, err := p.dquote(&skip, nil)
		return true, err
	case isNameStart(c):
		for !p.eof() && isNameChar(p.src[p.pos]) {
			p.pos++
		}
		return true, nil
	case strings.ContainsRune("@*#?-$!0123456789", c):
		p.pos++
		return true, nil
	}
	b.WriteRune('$')
	return false, nil
}

// nested parses a list on the same input up to its closing bracket.
func (p *shellParser) nested(ctx int) error {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > shellMaxDepth {
		return errors.New("nested too deep to parse")
	}
	// A token read ahead belongs to the outer list; none is, inside a word.
	saved := p.peeked
	p.peeked = nil
	if err := p.list(ctx); err != nil {
		return err
	}
	p.peeked = saved
	return nil
}

// arith skips an arithmetic expression after its ((, to its )).
func (p *shellParser) arith() error {
	depth := 0
	for !p.eof() {
		c := p.src[p.pos]
		switch {
		case c == '`' || (c == '$' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '('):
			return errors.New("a substitution inside arithmetic is not parsed")
		case c == '\\' || c == '\'':
			// bash pairs the brackets with these taken as quoting, and where
			// they do not pair as arithmetic it runs the text as commands.
			return errors.New("a backslash or a quote inside arithmetic is not parsed")
		case c == '"':
			p.pos++
			var skip strings.Builder
			if _, err := p.dquote(&skip, nil); err != nil {
				return err
			}
			continue
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ')' && p.pos+1 < len(p.src) && p.src[p.pos+1] == ')':
			p.pos += 2
			return nil
		case c == ')':
			return errors.New("arithmetic whose brackets do not pair")
		}
		p.pos++
	}
	return errors.New("arithmetic (( is not closed")
}

// param reads a parameter expansion after its ${, running the
// substitutions in it.
func (p *shellParser) param() error {
	var skip strings.Builder
	for {
		if p.eof() {
			return errors.New("an expansion ${ is not closed")
		}
		c := p.src[p.pos]
		switch c {
		case '}':
			p.pos++
			return nil
		case '\\':
			p.pos += 2
		case '\'':
			p.pos++
			for !p.eof() && p.src[p.pos] != '\'' {
				p.pos++
			}
			if p.eof() {
				return errors.New("a quote ' is not closed")
			}
			p.pos++
		case '"':
			p.pos++
			if _, err := p.dquote(&skip, nil); err != nil {
				return err
			}
		case '$':
			// $'...' is read with its escapes inside an expansion, in a
			// double-quoted string too.
			if _, err := p.dollar(&skip, false); err != nil {
				return err
			}
		case '`':
			p.pos++
			if err := p.backtick(); err != nil {
				return err
			}
		default:
			p.pos++
		}
	}
}

// backtick reads a `...` substitution after its opening mark and parses
// what it holds.
func (p *shellParser) backtick() error {
	var b strings.Builder
	for {
		if p.eof() {
			return errors.New("a substitution ` is not closed")
		}
		c := p.src[p.pos]
		if c == '`' {
			p.pos++
			break
		}
		if c == '\\' && p.pos+1 < len(p.src) && strings.ContainsRune("`\\$", p.src[p.pos+1]) {
			b.WriteRune(p.src[p.pos+1])
			p.pos += 2
			continue
		}
		b.WriteRune(c)
		p.pos++
	}
	return p.parse(b.String(), p.depth+1)
}

// heredocBodies reads, after a newline, the bodies of the here documents
// asked for on the line before it; an unquoted one is expanded by the
// shell, so its substitutions are parsed.
func (p *shellParser) heredocBodies() error {
	docs := p.heredocs
	p.heredocs = nil
	for _, d := range docs {
		if d.depth != p.depth {
			// bash reads these lines as the substitution's own commands,
			// and the body after it closes.
			return errors.New("a here document whose body would begin inside a substitution or a group begun after it is not parsed")
		}
		var body strings.Builder
		for {
			if p.eof() {
				break
			}
			end := p.pos
			for end < len(p.src) && p.src[end] != '\n' {
				end++
			}
			line := string(p.src[p.pos:end])
			p.pos = min(end+1, len(p.src))
			// In an unquoted one bash joins a line carried on with the next
			// before it looks for the end word, and dash looks for it
			// first: refused rather than read either way (C4's third hard
			// review).
			if !d.quoted && carriedOn(line) && !p.eof() {
				return errors.New("a line carried on in a here document whose end word is not quoted is not parsed: quote the end word (<<'EOF')")
			}
			check := line
			if d.strip {
				check = strings.TrimLeft(line, "\t")
			}
			if check == d.delim {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		if d.into != nil {
			d.into.texts = append(d.into.texts, body.String())
			if !d.quoted && strings.ContainsAny(body.String(), "$`") {
				d.into.expands = true
			}
		}
		if d.quoted {
			continue
		}
		sub := &shellParser{src: []rune(body.String()), depth: p.depth + 1, posix: p.posix, opEnd: -1}
		if sub.depth > shellMaxDepth {
			return errors.New("nested too deep to parse")
		}
		var skip strings.Builder
		for !sub.eof() {
			switch sub.src[sub.pos] {
			case '\\':
				sub.pos += 2
			case '$':
				if _, err := sub.dollar(&skip, true); err != nil {
					return err
				}
			case '`':
				sub.pos++
				if err := sub.backtick(); err != nil {
					return err
				}
			default:
				sub.pos++
			}
		}
		p.cmds = append(p.cmds, sub.cmds...)
	}
	return nil
}

// carriedOn says whether a line ends in a backslash that is not itself
// escaped.
func carriedOn(line string) bool {
	n := 0
	for n < len(line) && line[len(line)-1-n] == '\\' {
		n++
	}
	return n%2 == 1
}

// list reads commands to the end of its context.
func (p *shellParser) list(ctx int) error {
	for {
		t, err := p.peek()
		if err != nil {
			return err
		}
		switch {
		case t.kind == tokEOF:
			if ctx == ctxParen {
				return errors.New("a bracket ( is not closed")
			}
			return nil
		case t.kind == tokNewline:
			p.peeked = nil
		case t.kind == tokOp && t.op == ")":
			if ctx != ctxParen {
				return errors.New("a bracket ) closes nothing")
			}
			p.peeked = nil
			return nil
		case t.kind == tokOp && (t.op == ";;" || t.op == ";&" || t.op == ";;&"):
			if ctx != ctxCase {
				return fmt.Errorf("%s outside a case", t.op)
			}
			return nil
		case t.kind == tokOp && (t.op == ";" || t.op == "&" || t.op == "&&" || t.op == "||" || t.op == "|" || t.op == "|&"):
			p.peeked = nil
		case t.kind == tokWord && t.plain && t.word.Text == "esac" && ctx == ctxCase:
			return nil
		default:
			if err := p.command(); err != nil {
				return err
			}
		}
	}
}

// command reads one command where a command may begin.
func (p *shellParser) command() error {
	// (( arithmetic )) as a command.
	if !p.posix && p.peeked != nil && p.peeked.kind == tokOp && p.peeked.op == "(" && p.at("(") {
		p.peeked = nil
		p.pos++
		p.shapes = append(p.shapes, "an arithmetic command (( ))")
		return p.arith()
	}
	t, err := p.next()
	if err != nil {
		return err
	}
	if t.kind == tokOp && t.op == "(" {
		return p.nested(ctxParen)
	}
	if t.kind == tokWord && t.plain {
		switch t.word.Text {
		case "while", "until":
			p.shapes = append(p.shapes, "a loop ("+t.word.Text+")")
			return nil
		case "if", "then", "elif", "else", "fi", "do", "done", "{", "}", "!":
			// What follows is a command, or the end of one: held as it comes.
			return nil
		case "time":
			// A program to dash, and to bash after a pipe or as sh before
			// -p: a restricted entry's hold refuses it.
			p.shapes = append(p.shapes, "time")
			if p.posix {
				break
			}
			n, err := p.peek()
			if err != nil {
				return err
			}
			if n.kind == tokWord && n.plain && n.word.Text == "-p" {
				p.peeked = nil
				if n, err = p.peek(); err != nil {
					return err
				}
			}
			if n.kind == tokWord && n.plain && n.word.Text == "--" {
				p.peeked = nil
			}
			return nil
		case "for", "select":
			p.shapes = append(p.shapes, "a loop ("+t.word.Text+")")
			return p.forClause()
		case "case":
			// Its word and patterns are expanded with no command to hold
			// them: ${NAME:=value} there sets a variable.
			p.shapes = append(p.shapes, "a case")
			return p.caseClause()
		case "function":
			p.shapes = append(p.shapes, "a function")
			name, err := p.next()
			if err != nil {
				return err
			}
			if name.kind != tokWord {
				return errors.New("function with no name")
			}
			return p.functionBrackets()
		case "[[":
			if !p.posix {
				p.shapes = append(p.shapes, "a [[ ]] test")
				return p.cond()
			}
		case "coproc":
			return errors.New("coproc is not parsed")
		}
	}
	if t.kind == tokWord {
		// NAME () body: a function, whose body is held as it stands.
		n, err := p.peek()
		if err != nil {
			return err
		}
		if n.kind == tokOp && n.op == "(" && !t.assign {
			p.shapes = append(p.shapes, "a function")
			return p.functionBrackets()
		}
	}
	return p.simple(t)
}

// The place in a [[ ]] test's term, as bash's own reader of a test goes
// through it (parse.y, cond_term): where a term may begin (a word, !, a
// bracket); after a word that may be an operator on one word (-n); after a
// first word; after an operator; with the term whole.
const (
	condStart = iota
	condUnary
	condLeft
	condRight
	condDone
)

// condOne is a word that may be an operator on one word, to this bash or
// another: which letters are, differs between them.
var condOne = regexp.MustCompile(`^-.$`)

// cond skips a [[ ]] test after its opening word, to the ]] that closes
// it, running the substitutions in it. Inside one bash reads a pattern's
// brackets and bars as the word's own (the regular expression after =~,
// blanks inside its brackets included; a pattern's group, @(a|b)), which
// the reader of commands would take for operators: so it is read here,
// word by word as bash's reader of a test takes them. =~ is the operator
// where it stands after a term's first word, and there only. What this
// reader is not sure bash reads the same is refused: a # where a word
// begins outside the regular expression, =~ after a word that may be an
// operator on one word, a bracket where no group may begin, a blank
// inside a pattern's group, a line carried on next to a word.
func (p *shellParser) cond() error {
	var skip strings.Builder
	// regex: in the word after =~; depth its open brackets; first: at its beginning.
	regex, depth, first := false, 0, false
	state, inWord, wordAt := condStart, false, 0
	// endWord: a word ended before here.
	endWord := func() {
		if !inWord {
			return
		}
		inWord = false
		text := string(p.src[wordAt:p.pos])
		switch state {
		case condStart:
			switch {
			case text == "!":
			case condOne.MatchString(text):
				state = condUnary
			default:
				state = condLeft
			}
		case condLeft:
			state = condRight
		case condUnary, condRight:
			state = condDone
		}
	}
	after := func(n int) bool { return p.pos+n >= len(p.src) || isShellMeta(p.src[p.pos+n]) }
	for {
		if p.eof() {
			return errors.New("[[ is not closed")
		}
		c := p.src[p.pos]
		if regex {
			// The word after =~ ends, outside its own brackets, at a blank
			// and at any character that ends a word to the shell but ( and
			// |, which are the word's there: a ) is then the bracket of a
			// group of the test's.
			if !first && depth == 0 && c != '(' && c != '|' && isShellMeta(c) {
				regex, state = false, condDone
				continue
			}
			if first && c != ' ' && c != '\t' {
				if c == '#' || c == '\n' || (p.at("]]") && after(2)) || (c != '(' && c != '|' && isShellMeta(c)) {
					return errors.New("a [[ ]] whose =~ has no plain word after it is not parsed")
				}
				first = false
			}
			if c == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				return errors.New("a line carried on in the word after =~ is not parsed")
			}
		} else if !inWord {
			// Where a word may begin.
			switch {
			case p.at("]]") && after(2):
				p.pos += 2
				return nil
			case c == '#':
				return errors.New("a # where a word begins inside [[ ]] is not parsed: quote it, or put the comment outside")
			case p.at("=~") && after(2) && state == condUnary:
				return errors.New("=~ after a word that may be an operator on one word inside [[ ]] is not parsed")
			case p.at("=~") && after(2) && state == condLeft:
				regex, depth, first = true, 0, true
				p.pos += 2
				continue
			case c == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n':
				// A line carried on between words is a blank.
				if n := p.pos + 2; n < len(p.src) && p.src[n] != ' ' && p.src[n] != '\t' && p.src[n] != '\n' {
					return errors.New("a line carried on next to a word inside [[ ]] is not parsed")
				}
				p.pos += 2
				continue
			}
		} else if c == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
			return errors.New("a line carried on next to a word inside [[ ]] is not parsed")
		}
		// word: what is here is a word's, or its beginning.
		word := func() {
			if !regex && !inWord {
				inWord, wordAt = true, p.pos
			}
		}
		switch {
		case regex && c == '(':
			depth++
			p.pos++
		case regex && c == ')' && depth > 0:
			depth--
			p.pos++
		case c == '\n':
			endWord()
			p.pos++
			if err := p.heredocBodies(); err != nil {
				return err
			}
		case c == '\\':
			word()
			p.pos += 2
		case c == '\'':
			word()
			p.pos++
			for !p.eof() && p.src[p.pos] != '\'' {
				p.pos++
			}
			if p.eof() {
				return errors.New("a quote ' is not closed")
			}
			p.pos++
		case c == '"':
			word()
			p.pos++
			if _, err := p.dquote(&skip, nil); err != nil {
				return err
			}
		case c == '$':
			word()
			if _, err := p.dollar(&skip, false); err != nil {
				return err
			}
		case c == '`':
			word()
			p.pos++
			if err := p.backtick(); err != nil {
				return err
			}
		case (c == '<' || c == '>') && p.pos+1 < len(p.src) && p.src[p.pos+1] == '(' && !regex:
			// A process substitution is a word's.
			word()
			p.pos += 2
			if err := p.nested(ctxParen); err != nil {
				return err
			}
		case regex:
			p.pos++
		case c == '(' && inWord && strings.ContainsRune("?*+@!", p.src[p.pos-1]):
			// A pattern's group, @(a|b): the word's own, to its bracket.
			if err := p.condGroup(&skip); err != nil {
				return err
			}
		case c == '(':
			endWord()
			if state != condStart {
				return errors.New("a bracket inside [[ ]] where no group may begin is not parsed")
			}
			p.pos++
		case c == ')':
			endWord()
			state = condDone
			p.pos++
		case p.at("&&") || p.at("||"):
			endWord()
			state = condStart
			p.pos += 2
		case c == '<' || c == '>':
			endWord()
			if state == condLeft {
				state = condRight
			}
			p.pos++
		case isShellMeta(c):
			endWord()
			p.pos++
		default:
			word()
			p.pos++
		}
	}
}

// condGroup skips a pattern's group inside a [[ ]] test, from its opening
// bracket to the one that closes it. A blank inside one is refused: bash
// reads the group so only where it takes patterns, and with no blank in
// it the test ends at the same place either way.
func (p *shellParser) condGroup(skip *strings.Builder) error {
	depth := 0
	for {
		if p.eof() {
			return errors.New("a pattern's group inside [[ ]] is not closed")
		}
		c := p.src[p.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n':
			return errors.New("a blank inside a pattern's group inside [[ ]] is not parsed: quote it")
		case c == '(':
			depth++
			p.pos++
		case c == ')':
			depth--
			p.pos++
			if depth == 0 {
				return nil
			}
		case c == '\\':
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				return errors.New("a line carried on inside a pattern's group inside [[ ]] is not parsed")
			}
			p.pos += 2
		case c == '\'':
			p.pos++
			for !p.eof() && p.src[p.pos] != '\'' {
				p.pos++
			}
			if p.eof() {
				return errors.New("a quote ' is not closed")
			}
			p.pos++
		case c == '"':
			p.pos++
			if _, err := p.dquote(skip, nil); err != nil {
				return err
			}
		case c == '$':
			if _, err := p.dollar(skip, false); err != nil {
				return err
			}
		case c == '`':
			p.pos++
			if err := p.backtick(); err != nil {
				return err
			}
		default:
			p.pos++
		}
	}
}

// functionBrackets takes the () after a function's name, where they are.
func (p *shellParser) functionBrackets() error {
	n, err := p.peek()
	if err != nil {
		return err
	}
	if n.kind == tokOp && n.op == "(" {
		p.peeked = nil
		c, err := p.next()
		if err != nil {
			return err
		}
		if c.kind != tokOp || c.op != ")" {
			return errors.New("a bracket ( where a command's words stand")
		}
	}
	return nil
}

// forClause reads `for NAME [in WORDS]` (and select) up to its list; and
// `for (( ... ))`.
func (p *shellParser) forClause() error {
	for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
	if p.at("((") {
		p.pos += 2
		return p.arith()
	}
	for {
		t, err := p.peek()
		if err != nil {
			return err
		}
		switch {
		case t.kind == tokWord && t.plain && t.word.Text == "do":
			return nil
		case t.kind == tokWord:
			p.peeked = nil
		case t.kind == tokNewline || (t.kind == tokOp && t.op == ";"):
			return nil
		default:
			return errors.New("a for that does not read")
		}
	}
}

// caseClause reads `case WORD in PATTERN) LIST ;; ... esac`.
func (p *shellParser) caseClause() error {
	if t, err := p.next(); err != nil || t.kind != tokWord {
		return errors.New("a case with no word")
	}
	skipLines := func() error {
		for {
			t, err := p.peek()
			if err != nil {
				return err
			}
			if t.kind != tokNewline {
				return nil
			}
			p.peeked = nil
		}
	}
	if err := skipLines(); err != nil {
		return err
	}
	if t, err := p.next(); err != nil || t.kind != tokWord || !t.plain || t.word.Text != "in" {
		return errors.New("a case with no in")
	}
	for {
		if err := skipLines(); err != nil {
			return err
		}
		t, err := p.next()
		if err != nil {
			return err
		}
		if t.kind == tokEOF {
			return errors.New("a case is not closed")
		}
		if t.kind == tokWord && t.plain && t.word.Text == "esac" {
			return nil
		}
		// The patterns, to their closing bracket.
		for !(t.kind == tokOp && t.op == ")") {
			if t.kind == tokEOF || t.kind == tokNewline {
				return errors.New("a case's pattern is not closed")
			}
			if t, err = p.next(); err != nil {
				return err
			}
		}
		if err := p.list(ctxCase); err != nil {
			return err
		}
		t, err = p.next()
		if err != nil {
			return err
		}
		if t.kind == tokWord && t.plain && t.word.Text == "esac" {
			return nil
		}
		if t.kind != tokOp {
			return errors.New("a case is not closed")
		}
	}
}

// simple reads a simple command from its first token.
func (p *shellParser) simple(t shellTok) error {
	var cmd ShellCommand
	named := false
	for {
		switch {
		case t.kind == tokWord:
			if t.assign && !named {
				cmd.Assigned = true
				break
			}
			named = true
			cmd.Words = append(cmd.Words, t.word)
		case t.kind == tokOp && isRedirOp(t.op):
			target, err := p.next()
			if err != nil {
				return err
			}
			if target.kind != tokWord {
				return fmt.Errorf("a redirection %s with no word", t.op)
			}
			switch t.op {
			case "<<", "<<-":
				if target.word.Dynamic {
					return errors.New("a here document whose end word is not plain")
				}
				if strings.Contains(target.word.Text, "\n") {
					// bash takes the lines for one end word, dash ends the
					// body at the first of them.
					return errors.New("a here document whose end word holds a new line is not parsed")
				}
				if t.op == "<<-" && (target.word.Text == "" || strings.HasPrefix(target.word.Text, "\t")) {
					// bash matches the line as written against the word,
					// dash with its tabs taken off first.
					return errors.New("a here document <<- whose end word begins with a tab, or is empty, is not parsed")
				}
				if cmd.input == nil {
					cmd.input = &shellInput{}
				}
				p.heredocs = append(p.heredocs, shellHeredoc{delim: target.word.Text, strip: t.op == "<<-", quoted: !target.plain, into: cmd.input, depth: p.depth})
			case "<<<":
				if cmd.input == nil {
					cmd.input = &shellInput{}
				}
				if target.word.Dynamic {
					cmd.input.unknown = true
				} else {
					cmd.input.texts = append(cmd.input.texts, target.word.Text+"\n")
				}
			case "<&", ">&":
				// A descriptor's copy (2>&1, <&-) is no file; >&FILE is.
				w := target.word
				if !target.plain && !w.Dynamic {
					// bash takes a quoted - for a file's name, a quoted
					// number for a descriptor; dash refuses both.
					return fmt.Errorf("a quoted word after %s is not parsed: the shells differ on it", t.op)
				}
				// A descriptor (3, 3- to move it) or - to close: 1-2 is a
				// file.
				number := !w.Dynamic && shellFd.MatchString(w.Text)
				switch {
				case number:
				case strings.HasPrefix(w.raw, "-"):
					// bash closes the descriptor at the - and reads what
					// follows it as a new word, or a comment (>&-# ...); dash
					// refuses it. Refused rather than read either way (C4's
					// third hard review).
					return fmt.Errorf("a word right after %s- is not parsed: put a blank after the -", t.op)
				default:
					cmd.Redirs = append(cmd.Redirs, ShellRedir{Write: t.op == ">&", Target: w})
				}
			case "<":
				cmd.Redirs = append(cmd.Redirs, ShellRedir{Target: target.word})
			default:
				cmd.Redirs = append(cmd.Redirs, ShellRedir{Write: true, Target: target.word})
			}
		case t.kind == tokOp && t.op == "(":
			return errors.New("a bracket ( where a command's words stand")
		default:
			// A control operator, a newline or the end: not this command's.
			p.peeked = &t
			// A here document alone (after a group's closing bracket, say)
			// is kept: a shell inside the group may read it.
			if len(cmd.Words) > 0 || len(cmd.Redirs) > 0 || cmd.input != nil || cmd.Assigned {
				p.cmds = append(p.cmds, cmd)
			}
			return nil
		}
		var err error
		if t, err = p.next(); err != nil {
			return err
		}
	}
}
