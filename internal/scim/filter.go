package scim

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// A filter is the SCIM query language of RFC 7644 section 3.4.2.2: comparisons of an
// attribute with a value, joined by and, or and not, with parentheses. It is parsed
// into a tree and turned into SQL by walking the tree. No text of the filter reaches
// the SQL: a column name comes from a fixed table and a value is bound as a
// parameter, so a filter cannot change what a query does, only which rows it picks.

type filterNode interface{}

type cmpNode struct {
	attr  string // lower case, as written
	op    string // eq ne co sw ew pr
	value any    // string, bool, float64 or nil
}

type andNode struct{ l, r filterNode }
type orNode struct{ l, r filterNode }
type notNode struct{ n filterNode }

const (
	maxFilterLen   = 2048
	maxFilterDepth = 20
)

type filterError struct{ msg string }

func (e *filterError) Error() string { return e.msg }

func bad(format string, a ...any) error { return &filterError{fmt.Sprintf(format, a...)} }

type token struct {
	kind string // word, string, lparen, rparen, end
	text string
}

func lex(s string) ([]token, error) {
	var out []token
	rs := []rune(s)
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case unicode.IsSpace(r):
			i++
		case r == '(':
			out = append(out, token{kind: "lparen"})
			i++
		case r == ')':
			out = append(out, token{kind: "rparen"})
			i++
		case r == '"':
			var b strings.Builder
			i++
			closed := false
			for i < len(rs) {
				c := rs[i]
				if c == '\\' && i+1 < len(rs) {
					switch rs[i+1] {
					case '"', '\\', '/':
						b.WriteRune(rs[i+1])
					case 'n':
						b.WriteRune('\n')
					case 't':
						b.WriteRune('\t')
					default:
						return nil, bad("unknown escape \\%c in a string", rs[i+1])
					}
					i += 2
					continue
				}
				if c == '"' {
					closed = true
					i++
					break
				}
				b.WriteRune(c)
				i++
			}
			if !closed {
				return nil, bad("a string is not closed")
			}
			out = append(out, token{kind: "string", text: b.String()})
		default:
			j := i
			for j < len(rs) && !unicode.IsSpace(rs[j]) && rs[j] != '(' && rs[j] != ')' && rs[j] != '"' {
				j++
			}
			if j == i {
				return nil, bad("unexpected character %q", string(r))
			}
			out = append(out, token{kind: "word", text: string(rs[i:j])})
			i = j
		}
	}
	return append(out, token{kind: "end"}), nil
}

type parser struct {
	toks  []token
	pos   int
	depth int
}

func parseFilter(s string) (filterNode, error) {
	if len(s) > maxFilterLen {
		return nil, bad("the filter is longer than %d characters", maxFilterLen)
	}
	toks, err := lex(s)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != "end" {
		return nil, bad("unexpected text after the filter")
	}
	return n, nil
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) next() token { t := p.toks[p.pos]; p.pos++; return t }

func (p *parser) isWord(w string) bool {
	t := p.peek()
	return t.kind == "word" && strings.EqualFold(t.text, w)
}

func (p *parser) or() (filterNode, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.isWord("or") {
		p.next()
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		l = orNode{l, r}
	}
	return l, nil
}

func (p *parser) and() (filterNode, error) {
	l, err := p.unary()
	if err != nil {
		return nil, err
	}
	for p.isWord("and") {
		p.next()
		r, err := p.unary()
		if err != nil {
			return nil, err
		}
		l = andNode{l, r}
	}
	return l, nil
}

func (p *parser) unary() (filterNode, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxFilterDepth {
		return nil, bad("the filter nests deeper than %d levels", maxFilterDepth)
	}
	if p.isWord("not") {
		p.next()
		if p.peek().kind != "lparen" {
			return nil, bad("not must be followed by a parenthesis")
		}
		p.next()
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != "rparen" {
			return nil, bad("a parenthesis is not closed")
		}
		p.next()
		return notNode{n}, nil
	}
	if p.peek().kind == "lparen" {
		p.next()
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != "rparen" {
			return nil, bad("a parenthesis is not closed")
		}
		p.next()
		return n, nil
	}
	return p.comparison()
}

func (p *parser) comparison() (filterNode, error) {
	a := p.next()
	if a.kind != "word" {
		return nil, bad("expected an attribute name")
	}
	attr := strings.ToLower(a.text)
	if !validAttrName(attr) {
		return nil, bad("%q is not an attribute name", a.text)
	}
	o := p.next()
	if o.kind != "word" {
		return nil, bad("expected an operator after %s", a.text)
	}
	op := strings.ToLower(o.text)
	switch op {
	case "pr":
		return cmpNode{attr: attr, op: op}, nil
	case "eq", "ne", "co", "sw", "ew":
	case "gt", "ge", "lt", "le":
		return nil, bad("the operator %s is not supported", op)
	default:
		return nil, bad("%q is not an operator", o.text)
	}
	v := p.next()
	switch v.kind {
	case "string":
		return cmpNode{attr: attr, op: op, value: v.text}, nil
	case "word":
		switch strings.ToLower(v.text) {
		case "true":
			return cmpNode{attr: attr, op: op, value: true}, nil
		case "false":
			return cmpNode{attr: attr, op: op, value: false}, nil
		case "null":
			return cmpNode{attr: attr, op: op, value: nil}, nil
		}
		if f, err := strconv.ParseFloat(v.text, 64); err == nil {
			return cmpNode{attr: attr, op: op, value: f}, nil
		}
		return nil, bad("%q is not a value", v.text)
	}
	return nil, bad("expected a value after %s", o.text)
}

func validAttrName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		letter, digit := r >= 'a' && r <= 'z', r >= '0' && r <= '9'
		if !letter && !digit && !strings.ContainsRune(".$_-:", r) {
			return false
		}
	}
	return true
}

// column describes how one attribute is stored, for the resource a filter is on.
type column struct {
	name string
	// fold compares without regard to case, for attributes the RFC says are not case
	// exact, such as userName, by lowering both sides.
	fold bool
	// keyed means the column already holds the lower-cased value, so only the value is
	// lowered and the column can use its index.
	keyed bool
	// boolean is true for a column that holds a boolean.
	boolean bool
}

// sqlOf turns a filter into a WHERE clause and its arguments. cols maps an attribute
// to its column; an attribute not in it is an error, which the client sees as a bad
// filter and not as an empty result.
func sqlOf(n filterNode, cols map[string]column) (string, []any, error) {
	switch n := n.(type) {
	case andNode:
		return binary("AND", n.l, n.r, cols)
	case orNode:
		return binary("OR", n.l, n.r, cols)
	case notNode:
		s, a, err := sqlOf(n.n, cols)
		if err != nil {
			return "", nil, err
		}
		return "NOT (" + s + ")", a, nil
	case cmpNode:
		c, ok := cols[n.attr]
		if !ok {
			return "", nil, bad("the attribute %q cannot be filtered on", n.attr)
		}
		return comparison(n, c)
	}
	return "", nil, bad("the filter is empty")
}

func binary(op string, l, r filterNode, cols map[string]column) (string, []any, error) {
	ls, la, err := sqlOf(l, cols)
	if err != nil {
		return "", nil, err
	}
	rs, ra, err := sqlOf(r, cols)
	if err != nil {
		return "", nil, err
	}
	return "(" + ls + " " + op + " " + rs + ")", append(la, ra...), nil
}

func comparison(n cmpNode, c column) (string, []any, error) {
	if n.op == "pr" {
		if c.boolean {
			return c.name + " IS NOT NULL", nil, nil
		}
		return "(" + c.name + " IS NOT NULL AND " + c.name + " <> '')", nil, nil
	}
	if c.boolean {
		b, ok := n.value.(bool)
		if !ok || (n.op != "eq" && n.op != "ne") {
			return "", nil, bad("%s takes eq or ne and true or false", n.attr)
		}
		if n.op == "ne" {
			b = !b
		}
		return c.name + " = ?", []any{b}, nil
	}
	if n.value == nil {
		switch n.op {
		case "eq":
			return "(" + c.name + " IS NULL OR " + c.name + " = '')", nil, nil
		case "ne":
			return "(" + c.name + " IS NOT NULL AND " + c.name + " <> '')", nil, nil
		}
		return "", nil, bad("%s null is only for eq and ne", n.op)
	}
	v, ok := n.value.(string)
	if !ok {
		return "", nil, bad("%s compares with a string", n.attr)
	}
	col := c.name
	switch {
	case c.keyed:
		v = strings.ToLower(v)
	case c.fold:
		col = "LOWER(" + c.name + ")"
		v = strings.ToLower(v)
	}
	switch n.op {
	case "eq":
		return col + " = ?", []any{v}, nil
	case "ne":
		return col + " <> ?", []any{v}, nil
	case "co":
		return col + " LIKE ? ESCAPE '!'", []any{"%" + likeEscape(v) + "%"}, nil
	case "sw":
		return col + " LIKE ? ESCAPE '!'", []any{likeEscape(v) + "%"}, nil
	case "ew":
		return col + " LIKE ? ESCAPE '!'", []any{"%" + likeEscape(v)}, nil
	}
	return "", nil, bad("the operator %s is not supported", n.op)
}

// likeEscape makes a value match literally inside LIKE. ! is the escape character
// because a backslash means different things to Postgres and MySQL.
func likeEscape(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}
