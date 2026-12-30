package engine

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	maxMacroDepth   = 8
	floatEpsilon    = 1e-9
	bracketOverhead = 2
	twoCharOpLen    = 2
)

// TariffRule models one row from dbo.TARIFLOGIK.
type TariffRule struct {
	TariffID  int
	RuleNo    string // e.g. "*00001", "A11001", "C10101"
	Condition string // TLB
	Formula   string // TLF
	Target    string // TLZKT
}

// TariffEnv provides day/month variables and mutable account values for
// evaluating dbo.TARIFLOGIK conditions and formulas.
type TariffEnv struct {
	Date      time.Time
	Accounts  map[string]float64
	KeyCounts map[string]float64 // booking key -> count on Date (for [*ES<code>])
}

func (e *TariffEnv) account(id string) float64 {
	if e == nil || e.Accounts == nil {
		return 0
	}
	return e.Accounts[id]
}

func (e *TariffEnv) setAccount(id string, v float64) {
	if e == nil || id == "" {
		return
	}
	if e.Accounts == nil {
		e.Accounts = make(map[string]float64)
	}
	e.Accounts[id] = v
}

func (e *TariffEnv) keyCount(code string) float64 {
	if e == nil || e.KeyCounts == nil {
		return 0
	}
	return e.KeyCounts[strings.ToUpper(strings.TrimSpace(code))]
}

// EvaluateTariffPhase executes all rules for tariffID whose RuleNo begins with
// phase ('A' for daily rules, 'C' for monthly rules), expanding [*MK<id>] macros.
func EvaluateTariffPhase(phase byte, rulesByTariff map[int][]TariffRule, tariffID int, env *TariffEnv) error {
	return evalPhaseDepth(phase, rulesByTariff, tariffID, env, 0)
}

func evalPhaseDepth(phase byte, rulesByTariff map[int][]TariffRule, tariffID int, env *TariffEnv, depth int) error {
	if depth > maxMacroDepth {
		return fmt.Errorf("tariff macro recursion limit exceeded at tariff %d", tariffID)
	}
	for _, r := range rulesByTariff[tariffID] {
		if len(r.RuleNo) == 0 || r.RuleNo[0] != phase {
			continue
		}
		if err := evalSingleRule(phase, rulesByTariff, r, env, depth); err != nil {
			return err
		}
	}
	return nil
}

func evalSingleRule(phase byte, rulesByTariff map[int][]TariffRule, r TariffRule, env *TariffEnv, depth int) error {
	if cond := strings.TrimSpace(r.Condition); cond != "" {
		ok, err := EvalTariffBool(cond, env)
		if err != nil {
			return fmt.Errorf("rule %d/%s cond %q: %w", r.TariffID, r.RuleNo, cond, err)
		}
		if !ok {
			return nil
		}
	}
	formula := strings.TrimSpace(r.Formula)
	if macroID, isMacro := parseMacroRef(formula); isMacro {
		return evalPhaseDepth(phase, rulesByTariff, macroID, env, depth+1)
	}
	target := strings.TrimSpace(r.Target)
	if target == "" || strings.EqualFold(target, "tar") || formula == "" {
		return nil
	}
	val, err := EvalTariffExpr(formula, env)
	if err != nil {
		return fmt.Errorf("rule %d/%s formula %q: %w", r.TariffID, r.RuleNo, formula, err)
	}
	env.setAccount(target, val)
	return nil
}

func parseMacroRef(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[*MK") || !strings.HasSuffix(s, "]") {
		return 0, false
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(s, "[*MK"), "]"))
	if err != nil {
		return 0, false
	}
	return id, true
}

// EvalTariffBool evaluates a dbo.TARIFLOGIK condition expression to a boolean.
func EvalTariffBool(expr string, env *TariffEnv) (bool, error) {
	v, err := EvalTariffExpr(expr, env)
	if err != nil {
		return false, err
	}
	return math.Abs(v) > floatEpsilon, nil
}

// EvalTariffExpr parses and evaluates a dbo.TARIFLOGIK expression.
func EvalTariffExpr(expr string, env *TariffEnv) (float64, error) {
	toks, err := tokenizeTariffExpr(expr)
	if err != nil {
		return 0, err
	}
	if len(toks) == 0 {
		return 0, nil
	}
	p := &exprParser{toks: toks, env: env}
	val, err := p.parseOr()
	if err != nil {
		return 0, err
	}
	if p.pos < len(p.toks) {
		return 0, fmt.Errorf("unexpected token %q", p.toks[p.pos].text)
	}
	return val, nil
}

type tokKind int

const (
	tokNumber tokKind = iota
	tokBracket
	tokIdent
	tokOp
	tokLParen
	tokRParen
	tokComma
)

type exprToken struct {
	kind tokKind
	text string
}

func tokenizeTariffExpr(s string) ([]exprToken, error) {
	var out []exprToken
	for i := 0; i < len(s); {
		ch := s[i]
		if unicode.IsSpace(rune(ch)) {
			i++
			continue
		}
		tok, next, err := scanOneToken(s, i)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
		i = next
	}
	return out, nil
}

func scanOneToken(s string, i int) (exprToken, int, error) {
	switch s[i] {
	case '(':
		return exprToken{kind: tokLParen, text: "("}, i + 1, nil
	case ')':
		return exprToken{kind: tokRParen, text: ")"}, i + 1, nil
	case ',':
		return exprToken{kind: tokComma, text: ","}, i + 1, nil
	case '[':
		end := strings.IndexByte(s[i+1:], ']')
		if end < 0 {
			return exprToken{}, 0, fmt.Errorf("unterminated '[' in %q", s)
		}
		return exprToken{kind: tokBracket, text: s[i+1 : i+1+end]}, i + end + bracketOverhead, nil
	case '+', '-', '*', '/', '=':
		return exprToken{kind: tokOp, text: s[i : i+1]}, i + 1, nil
	case '<', '>':
		return scanComparisonToken(s, i), nextCompPos(s, i), nil
	default:
		return scanNumOrIdent(s, i)
	}
}

func scanComparisonToken(s string, i int) exprToken {
	if i+1 < len(s) {
		two := s[i : i+twoCharOpLen]
		if two == "<=" || two == ">=" || two == "<>" {
			return exprToken{kind: tokOp, text: two}
		}
	}
	return exprToken{kind: tokOp, text: s[i : i+1]}
}

func nextCompPos(s string, i int) int {
	if i+1 < len(s) {
		two := s[i : i+twoCharOpLen]
		if two == "<=" || two == ">=" || two == "<>" {
			return i + twoCharOpLen
		}
	}
	return i + 1
}

func scanNumOrIdent(s string, i int) (exprToken, int, error) {
	ch := s[i]
	if ch >= '0' && ch <= '9' || ch == '.' {
		j := i + 1
		for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == '.' || s[j] == ',') {
			j++
		}
		return exprToken{kind: tokNumber, text: strings.ReplaceAll(s[i:j], ",", ".")}, j, nil
	}
	if unicode.IsLetter(rune(ch)) || ch == '_' {
		j := i + 1
		for j < len(s) && (unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j])) || s[j] == '_') {
			j++
		}
		return exprToken{kind: tokIdent, text: strings.ToLower(s[i:j])}, j, nil
	}
	return exprToken{}, 0, fmt.Errorf("unexpected character %q in %q", ch, s)
}

type exprParser struct {
	toks []exprToken
	pos  int
	env  *TariffEnv
}

func (p *exprParser) peek() (exprToken, bool) {
	if p.pos >= len(p.toks) {
		return exprToken{}, false
	}
	return p.toks[p.pos], true
}

func (p *exprParser) parseLogical(kw string, nextFn func() (float64, error), combine func(a, b bool) bool) (float64, error) {
	left, err := nextFn()
	if err != nil {
		return 0, err
	}
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != tokIdent || tok.text != kw {
			return left, nil
		}
		p.pos++
		right, err := nextFn()
		if err != nil {
			return 0, err
		}
		if combine(math.Abs(left) > floatEpsilon, math.Abs(right) > floatEpsilon) {
			left = 1
		} else {
			left = 0
		}
	}
}

func (p *exprParser) parseOr() (float64, error) {
	return p.parseLogical("or", p.parseAnd, func(a, b bool) bool { return a || b })
}

func (p *exprParser) parseAnd() (float64, error) {
	return p.parseLogical("and", p.parseComparison, func(a, b bool) bool { return a && b })
}

func (p *exprParser) parseComparison() (float64, error) {
	left, err := p.parseAddSub()
	if err != nil {
		return 0, err
	}
	tok, ok := p.peek()
	if !ok || tok.kind != tokOp || !isComparisonOp(tok.text) {
		return left, nil
	}
	p.pos++
	right, err := p.parseAddSub()
	if err != nil {
		return 0, err
	}
	if applyComparison(tok.text, left, right) {
		return 1, nil
	}
	return 0, nil
}

func isComparisonOp(op string) bool {
	return op == "=" || op == "<>" || op == "<" || op == "<=" || op == ">" || op == ">="
}

func applyComparison(op string, a, b float64) bool {
	switch op {
	case "=":
		return math.Abs(a-b) <= floatEpsilon
	case "<>":
		return math.Abs(a-b) > floatEpsilon
	case "<":
		return a < b-floatEpsilon
	case "<=":
		return a <= b+floatEpsilon
	case ">":
		return a > b+floatEpsilon
	case ">=":
		return a >= b-floatEpsilon
	default:
		return false
	}
}

func (p *exprParser) parseAddSub() (float64, error) {
	left, err := p.parseMulDiv()
	if err != nil {
		return 0, err
	}
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != tokOp || (tok.text != "+" && tok.text != "-") {
			return left, nil
		}
		p.pos++
		right, err := p.parseMulDiv()
		if err != nil {
			return 0, err
		}
		if tok.text == "+" {
			left += right
		} else {
			left -= right
		}
	}
}

func (p *exprParser) parseMulDiv() (float64, error) {
	left, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != tokOp || (tok.text != "*" && tok.text != "/") {
			return left, nil
		}
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return 0, err
		}
		if tok.text == "*" {
			left *= right
			continue
		}
		if math.Abs(right) <= floatEpsilon {
			left = 0
		} else {
			left /= right
		}
	}
}

func (p *exprParser) parseUnary() (float64, error) {
	tok, ok := p.peek()
	if !ok {
		return 0, errors.New("unexpected end of expression")
	}
	if tok.kind == tokOp && tok.text == "-" {
		p.pos++
		v, err := p.parseUnary()
		return -v, err
	}
	if tok.kind == tokOp && tok.text == "+" {
		p.pos++
		return p.parseUnary()
	}
	return p.parsePrimary()
}

func (p *exprParser) parsePrimary() (float64, error) {
	tok, ok := p.peek()
	if !ok {
		return 0, errors.New("unexpected end of expression")
	}
	p.pos++
	switch tok.kind {
	case tokNumber:
		v, err := strconv.ParseFloat(tok.text, 64)
		if err != nil {
			return 0, fmt.Errorf("parse number %q: %w", tok.text, err)
		}
		return v, nil
	case tokBracket:
		return evalBracketToken(tok.text, p.env), nil
	case tokLParen:
		v, err := p.parseOr()
		if err != nil {
			return 0, err
		}
		closeTok, ok := p.peek()
		if !ok || closeTok.kind != tokRParen {
			return 0, errors.New("missing closing ')'")
		}
		p.pos++
		return v, nil
	case tokIdent:
		return p.parseFuncCall(tok.text)
	case tokOp, tokRParen, tokComma:
		return 0, fmt.Errorf("unexpected token %q", tok.text)
	default:
		return 0, fmt.Errorf("unexpected token %q", tok.text)
	}
}

func (p *exprParser) parseFuncCall(name string) (float64, error) {
	openTok, ok := p.peek()
	if !ok || openTok.kind != tokLParen {
		return 0, fmt.Errorf("expected '(' after function %q", name)
	}
	p.pos++
	for {
		tok, has := p.peek()
		if !has {
			return 0, fmt.Errorf("unterminated call to %q", name)
		}
		if tok.kind == tokRParen {
			p.pos++
			break
		}
		if _, err := p.parseOr(); err != nil {
			return 0, err
		}
		if next, hasNext := p.peek(); hasNext && next.kind == tokComma {
			p.pos++
		}
	}
	if name == "weekday" {
		if p.env == nil {
			return 0, nil
		}
		return float64(ISOWeekday(p.env.Date)), nil
	}
	return 0, fmt.Errorf("unsupported tariff function %q", name)
}

func evalBracketToken(raw string, env *TariffEnv) float64 {
	s := strings.TrimSpace(raw)
	if env == nil || s == "" {
		return 0
	}
	if !strings.HasPrefix(s, "*") {
		return env.account(s)
	}
	upper := strings.ToUpper(s)
	switch {
	case upper == "*D":
		return float64(env.Date.Day())
	case upper == "*T":
		return float64(env.Date.Day())
	case upper == "*M":
		return float64(env.Date.Month())
	case upper == "*J":
		return float64(env.Date.Year())
	case strings.HasPrefix(upper, "*ES"):
		return env.keyCount(s[3:])
	default:
		return 0
	}
}
