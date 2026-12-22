package guard

import (
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"mvdan.cc/sh/v3/syntax"
)

const (
	maxClassifyDepth = 8
	maxCommandBytes  = 64 << 10
	maxASTNodes      = 4096
)

type stdinKind uint8

const (
	stdinNone stdinKind = iota
	stdinPipe
	stdinHeredoc
	stdinFile
)

type pipeInput struct {
	kind stdinKind
	text string
	ok   bool
	// empty marks a stdinFile redirect from /dev/null, which supplies no input.
	empty bool
}

type classifier struct {
	rules []string
	depth int
	nodes *int
}

// UnparsableCommandReason is the reason given when the shell parser rejects
// a command: what would run cannot be determined, so the user decides. The
// parser's message is kept in Ruling.Detail.
var UnparsableCommandReason = msg.T("The command syntax cannot be parsed, so what it would run cannot be determined")

func ClassifyCommand(command string, rules []string) Ruling {
	nodes := 0
	return classifyCommandText(command, rules, 0, &nodes)
}

func classifyCommandText(command string, rules []string, depth int, nodes *int) (result Ruling) {
	result = Allow()
	if matchDangerRule(command, rules) {
		result = CustomRuleHit(msg.T("Matches a custom dangerous rule"))
	}
	if depth > maxClassifyDepth {
		return Worst(result, Indeterminate(msg.T("The command is nested too deeply to analyze safely")))
	}
	if len(command) > maxCommandBytes {
		return Worst(result, Indeterminate(msg.T("The command exceeds the analysis budget and cannot be analyzed safely")))
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		unparsed := Indeterminate(UnparsableCommandReason)
		unparsed.Detail = err.Error()
		return Worst(result, unparsed)
	}
	c := &classifier{rules: rules, depth: depth, nodes: nodes}
	defer func() {
		if recovered := recover(); recovered != nil {
			result = Worst(result, Indeterminate(msg.T("The command structure is abnormal and cannot be analyzed safely")))
		}
	}()
	return Worst(result, c.classifyStmts(file.Stmts, pipeInput{}))
}

func (c *classifier) classifyText(text string) Ruling {
	return classifyCommandText(text, c.rules, c.depth+1, c.nodes)
}

func (c *classifier) child() *classifier {
	return &classifier{rules: c.rules, depth: c.depth + 1, nodes: c.nodes}
}

func (c *classifier) overBudget() bool {
	*c.nodes++
	return *c.nodes > maxASTNodes
}

func (c *classifier) classifyStmts(stmts []*syntax.Stmt, pipeIn pipeInput) Ruling {
	result := Allow()
	for _, stmt := range stmts {
		result = Worst(result, c.classifyStmt(stmt, pipeIn))
		if result.Risk == Forbidden {
			return result
		}
	}
	return result
}

func (c *classifier) classifyStmt(stmt *syntax.Stmt, pipeIn pipeInput) Ruling {
	if c.overBudget() {
		return Indeterminate(msg.T("The command structure exceeds the analysis budget"))
	}
	if stmt == nil {
		return Allow()
	}

	redirResult, stdin := c.classifyRedirects(stmt.Redirs)
	if stdin != nil {
		pipeIn = *stdin
	}
	result := redirResult
	switch cmd := stmt.Cmd.(type) {
	case nil:

	case *syntax.CallExpr:
		result = Worst(result, c.classifyCallExpr(cmd, pipeIn))
	case *syntax.BinaryCmd:
		result = Worst(result, c.classifyBinaryCmd(cmd, pipeIn))
	case *syntax.Subshell:
		result = Worst(result, c.classifyStmts(cmd.Stmts, pipeIn))
	case *syntax.Block:
		result = Worst(result, c.classifyStmts(cmd.Stmts, pipeIn))
	case *syntax.IfClause:
		result = Worst(result, c.classifyIfClause(cmd, pipeIn))
	case *syntax.WhileClause:
		result = Worst(result, c.classifyStmts(cmd.Cond, pipeIn), c.classifyStmts(cmd.Do, pipeIn))
	case *syntax.ForClause:
		result = Worst(result, c.classifyForClause(cmd, pipeIn))
	case *syntax.CaseClause:
		result = Worst(result, c.classifyCaseClause(cmd, pipeIn))
	case *syntax.FuncDecl:

		result = Worst(result, Indeterminate(msg.T("A function definition would make later calls impossible to review")))
	case *syntax.ArithmCmd:

		ruling := Allow()
		c.classifyArithmExpr(cmd.X, &ruling)
		result = Worst(result, ruling, Indeterminate(msg.T("The arithmetic command cannot be analyzed safely")))
	case *syntax.LetClause:
		ruling := Allow()
		for _, expr := range cmd.Exprs {
			c.classifyArithmExpr(expr, &ruling)
		}
		result = Worst(result, ruling, Indeterminate(msg.T("The arithmetic command cannot be analyzed safely")))
	case *syntax.TestClause:

		result = Worst(result, c.classifyTestExpr(cmd.X))
	case *syntax.DeclClause:
		// Prefix assignments ("a=$(cmd) export b") run their substitutions too.
		for _, assign := range cmd.Assigns {
			result = Worst(result, c.classifyAssign(assign))
		}
		for _, assign := range cmd.Args {
			result = Worst(result, c.classifyAssign(assign))
		}
	case *syntax.TimeClause:
		result = Worst(result, c.classifyStmt(cmd.Stmt, pipeIn))
	case *syntax.CoprocClause:

		result = Worst(result, c.classifyStmt(cmd.Stmt, pipeInput{kind: stdinPipe}))
	default:
		result = Worst(result, Indeterminate(msg.T("The command structure is not recognized")))
	}
	return result
}

func (c *classifier) classifyTestExpr(expr syntax.TestExpr) Ruling {
	result := Allow()
	if expr == nil {
		return result
	}
	switch e := expr.(type) {
	case *syntax.BinaryTest:
		result = Worst(result, c.classifyTestExpr(e.X), c.classifyTestExpr(e.Y))
	case *syntax.UnaryTest:
		result = Worst(result, c.classifyTestExpr(e.X))
	case *syntax.ParenTest:
		result = Worst(result, c.classifyTestExpr(e.X))
	case *syntax.Word:
		if _, ok := c.literalWord(e, &result); !ok {
			result = Worst(result, Indeterminate(msg.T("The test expression contains dynamic substitution")))
		}
	}
	return result
}

func (c *classifier) classifyIfClause(clause *syntax.IfClause, pipeIn pipeInput) Ruling {
	if clause == nil {
		return Allow()
	}
	return Worst(c.classifyStmts(clause.Cond, pipeIn), c.classifyStmts(clause.Then, pipeIn), c.classifyIfClause(clause.Else, pipeIn))
}

func (c *classifier) classifyForClause(clause *syntax.ForClause, pipeIn pipeInput) Ruling {
	result := c.classifyStmts(clause.Do, pipeIn)
	switch loop := clause.Loop.(type) {
	case *syntax.WordIter:
		for _, item := range loop.Items {
			ruling := Allow()
			if _, ok := c.literalWord(item, &ruling); !ok {
				result = Worst(result, Indeterminate(msg.T("The loop iteration value contains dynamic substitution")), ruling)
			}
		}
	case *syntax.CStyleLoop:

		ruling := Allow()
		c.classifyArithmExpr(loop.Init, &ruling)
		c.classifyArithmExpr(loop.Cond, &ruling)
		c.classifyArithmExpr(loop.Post, &ruling)
		result = Worst(result, ruling, Indeterminate(msg.T("C-style loops cannot be analyzed safely")))
	default:
		result = Worst(result, Indeterminate(msg.T("C-style loops cannot be analyzed safely")))
	}
	return result
}

func (c *classifier) classifyCaseClause(clause *syntax.CaseClause, pipeIn pipeInput) Ruling {
	result := Allow()
	ruling := Allow()
	if _, ok := c.literalWord(clause.Word, &ruling); !ok {
		result = Worst(result, Indeterminate(msg.T("case value contains dynamic substitution")), ruling)
	}
	for _, item := range clause.Items {

		for _, pattern := range item.Patterns {
			ruling := Allow()
			if _, ok := c.literalWord(pattern, &ruling); !ok {
				result = Worst(result, Indeterminate(msg.T("case pattern contains dynamic substitution")), ruling)
			}
		}
		for _, body := range item.Stmts {
			result = Worst(result, c.classifyStmt(body, pipeIn))
		}
	}
	return result
}

func (c *classifier) classifyBinaryCmd(cmd *syntax.BinaryCmd, pipeIn pipeInput) Ruling {
	if c.overBudget() {
		return Indeterminate(msg.T("The command structure exceeds the analysis budget"))
	}
	switch cmd.Op {
	case syntax.AndStmt, syntax.OrStmt:
		return Worst(c.classifyStmt(cmd.X, pipeIn), c.classifyStmt(cmd.Y, pipeIn))
	case syntax.Pipe, syntax.PipeAll:
		left := c.classifyStmt(cmd.X, pipeIn)
		text, ok := c.pipeProducer(cmd.X)
		right := c.classifyStmt(cmd.Y, pipeInput{kind: stdinPipe, text: text, ok: ok})
		return Worst(left, right)
	}
	return Indeterminate(msg.T("Unrecognized command connector"))
}

func (c *classifier) pipeProducer(stmt *syntax.Stmt) (string, bool) {
	if stmt == nil {
		return "", false
	}
	if bin, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
		if bin.Op == syntax.Pipe || bin.Op == syntax.PipeAll {
			return c.pipeProducer(bin.Y)
		}
		return "", false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return "", false
	}
	discarded := Allow()
	argv := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		text, ok := c.literalWord(word, &discarded)
		if !ok {
			return "", false
		}
		argv = append(argv, text)
	}
	switch commandName(argv[0]) {
	case "echo":
		args := argv[1:]
		for len(args) > 0 && echoOption(args[0]) {
			args = args[1:]
		}
		for _, arg := range args {
			if strings.ContainsRune(arg, '\\') {
				return "", false
			}
		}
		return strings.Join(args, " "), true
	case "printf":
		return printfProducer(argv[1:])
	case "cat":

		for _, arg := range argv[1:] {
			if arg == "-" || strings.HasPrefix(arg, "-") {
				continue
			}
			return "", false
		}

		var hdoc *syntax.Redirect
		for _, r := range stmt.Redirs {
			switch r.Op {
			case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc, syntax.RdrIn, syntax.RdrInOut, syntax.DplIn:
				hdoc = r
			}
		}
		if hdoc == nil {
			return "", false
		}
		switch hdoc.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if hdoc.Hdoc == nil {
				return "", false
			}
			body, ok := c.literalWord(hdoc.Hdoc, &discarded)
			return body, ok
		case syntax.WordHdoc:
			text, ok := c.literalWord(hdoc.Word, &discarded)
			return text + "\n", ok
		}
		return "", false
	}
	return "", false
}

func printfProducer(args []string) (string, bool) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		if args[0] == "--" {

			args = args[1:]
			break
		}
		if args[0] == "-v" {

			return "", true
		}

		return "", true
	}
	if len(args) == 0 {
		return "", true
	}
	format := args[0]
	rest := args[1:]
	argIndex := 0
	var out strings.Builder
	for {
		consumed := 0
		takeArg := func(numeric bool) string {
			if argIndex < len(rest) {
				value := rest[argIndex]
				argIndex++
				consumed++
				return value
			}
			if numeric {
				return "0"
			}
			return ""
		}
		for i := 0; i < len(format); i++ {
			ch := format[i]
			if ch == '\\' {
				if i+1 >= len(format) {
					return "", false
				}
				i++
				switch format[i] {
				case 'n':
					out.WriteByte('\n')
				case 't':
					out.WriteByte('\t')
				case 'r':
					out.WriteByte('\r')
				case 'a':
					out.WriteByte('\a')
				case 'b':
					out.WriteByte('\b')
				case 'f':
					out.WriteByte('\f')
				case 'v':
					out.WriteByte('\v')
				case '\\':
					out.WriteByte('\\')
				case 'c':
					return out.String(), true
				default:
					return "", false
				}
				continue
			}
			if ch != '%' {
				out.WriteByte(ch)
				continue
			}
			if i+1 >= len(format) {
				return "", false
			}
			i++
			for i < len(format) && strings.ContainsRune("-+ #0.123456789", rune(format[i])) {
				i++
			}
			if i >= len(format) {
				return "", false
			}
			switch format[i] {
			case '%':
				out.WriteByte('%')
			case 's', 'c':
				out.WriteString(takeArg(false))
			case 'd', 'i', 'o', 'u', 'x', 'X', 'f', 'e', 'E', 'g', 'G':
				out.WriteString(takeArg(true))
			default:
				return "", false
			}
		}

		if consumed == 0 || argIndex >= len(rest) {
			break
		}
	}
	return out.String(), true
}

func echoOption(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' {
		return false
	}
	for _, r := range arg[1:] {
		if r != 'n' && r != 'e' && r != 'E' {
			return false
		}
	}
	return true
}

func (c *classifier) classifyRedirects(redirs []*syntax.Redirect) (Ruling, *pipeInput) {
	result := Allow()
	var stdin *pipeInput
	writes := 0
	lastWriteTarget := ""
	for _, r := range redirs {
		ruling, write, target, in := c.classifyRedirect(r)
		result = Worst(result, ruling)
		if result.Risk == Forbidden {
			return result, nil
		}
		if write {
			writes++
			lastWriteTarget = target
		}
		if in != nil {
			stdin = in
		}
	}

	if writes > 0 && !(writes == 1 && lastWriteTarget == "/dev/null") {
		result = Worst(result, Confirm(KindWriteFS, msg.T("Writes output to a file")))
	}
	return result, stdin
}

func (c *classifier) classifyRedirect(r *syntax.Redirect) (Ruling, bool, string, *pipeInput) {
	switch r.Op {
	case syntax.Hdoc, syntax.DashHdoc:
		return c.classifyHeredoc(r)
	case syntax.WordHdoc:
		result := Allow()
		text, ok := c.literalWord(r.Word, &result)
		if !ok {
			result = Worst(result, Indeterminate(msg.T("The here-string contains dynamic substitution")))
		}
		return result, false, "", &pipeInput{kind: stdinHeredoc, text: text + "\n", ok: ok}
	case syntax.RdrIn:
		target, ruling := c.redirectTarget(r)
		if isNetworkDevice(target) {
			return Worst(ruling, Dangerous(msg.T("Redirection to a network device"))), false, "", nil
		}
		return ruling, false, "", &pipeInput{kind: stdinFile, empty: target == "/dev/null"}
	case syntax.RdrInOut:
		target, ruling := c.redirectTarget(r)
		if isNetworkDevice(target) {
			return Worst(ruling, Dangerous(msg.T("Redirection to a network device"))), false, "", nil
		}
		return Worst(ruling, writeTargetRuling(target)), true, target, nil
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		target, ruling := c.redirectTarget(r)
		if isNetworkDevice(target) {
			return Worst(ruling, Dangerous(msg.T("Redirection to a network device"))), false, "", nil
		}
		return Worst(ruling, writeTargetRuling(target)), true, target, nil
	case syntax.DplOut:
		result := Allow()
		word, ok := c.literalWord(r.Word, &result)
		if !ok {
			return Worst(result, Indeterminate(msg.T("The redirection target contains dynamic substitution"))), false, "", nil
		}
		if word == "-" || isNumeric(word) {
			return result, false, "", nil
		}

		if isNetworkDevice(word) {
			return Worst(result, Dangerous(msg.T("Redirection to a network device"))), false, "", nil
		}
		return Worst(result, writeTargetRuling(word)), true, word, nil
	case syntax.DplIn:
		result := Allow()
		word, ok := c.literalWord(r.Word, &result)
		if !ok {
			return Worst(result, Indeterminate(msg.T("The redirection target contains dynamic substitution"))), false, "", nil
		}
		if word == "-" || isNumeric(word) {
			return result, false, "", nil
		}
		return result, false, "", &pipeInput{kind: stdinFile}
	}
	return Indeterminate(msg.T("Unrecognized redirection")), false, "", nil
}

func (c *classifier) classifyHeredoc(r *syntax.Redirect) (Ruling, bool, string, *pipeInput) {
	if r.N != nil && r.N.Value != "" && r.N.Value != "0" {
		return Indeterminate(msg.T("File descriptor redirection other than the standard ones cannot be analyzed safely")), false, "", nil
	}
	if r.Hdoc == nil {
		return Indeterminate(msg.T("The here-document content is missing")), false, "", nil
	}
	result := Allow()
	if !r.ClosePos.IsValid() {
		// A terminal keeps reading the body from whatever is typed next.
		result = Indeterminate(UnparsableCommandReason)
	}
	text, ok := c.literalWord(r.Hdoc, &result)
	if !ok {
		result = Worst(result, Indeterminate(msg.T("The here-document contains dynamic substitution")))
	}
	return result, false, "", &pipeInput{kind: stdinHeredoc, text: text, ok: ok}
}

func (c *classifier) redirectTarget(r *syntax.Redirect) (string, Ruling) {
	if r.N != nil && r.N.Value != "" && !isNumeric(r.N.Value) {
		return "", Indeterminate(msg.T("File descriptor redirection other than the standard ones cannot be analyzed safely"))
	}
	result := Allow()
	target, ok := c.literalWord(r.Word, &result)
	if !ok {
		return "", Worst(result, Indeterminate(msg.T("The redirection target contains dynamic substitution")))
	}
	if strings.ContainsAny(target, "*?[") {
		return "", Worst(result, Indeterminate(msg.T("The redirection target contains wildcards")))
	}
	return target, result
}

func writeTargetRuling(target string) Ruling {
	if isCriticalWriteTarget(target) {
		return Deny(msg.T("Writing to critical system paths is not allowed"))
	}
	if isBlockDevice(target) {
		return Deny(msg.T("Writing directly to block devices is not allowed"))
	}
	return Allow()
}

func isNetworkDevice(target string) bool {
	return strings.Contains(target, "/dev/tcp/") || strings.Contains(target, "/dev/udp/")
}

func isNumeric(value string) bool {
	_, err := strconv.Atoi(value)
	return err == nil
}

func (c *classifier) literalArgv(words []*syntax.Word) ([]string, bool, Ruling) {
	result := Allow()
	argv := make([]string, 0, len(words))
	provable := true
	for _, word := range words {
		text, ok := c.literalWord(word, &result)
		if !ok {
			provable = false
		}
		argv = append(argv, text)
	}
	if !provable {
		result = Worst(Indeterminate(msg.T("The command contains dynamic content such as $(…) or variable-built command names, so what will actually run cannot be determined beforehand")), result)
	}
	return argv, provable, result
}

func (c *classifier) literalWord(word *syntax.Word, result *Ruling) (string, bool) {
	if word == nil {
		return "", true
	}
	return c.literalParts(word.Parts, result)
}

func (c *classifier) literalParts(parts []syntax.WordPart, result *Ruling) (string, bool) {
	var out strings.Builder
	ok := true
	for _, part := range parts {
		text, partOK := c.literalPart(part, result)
		out.WriteString(text)
		ok = ok && partOK
	}
	return out.String(), ok
}

func (c *classifier) literalPart(part syntax.WordPart, result *Ruling) (string, bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		return p.Value, true
	case *syntax.SglQuoted:
		if p.Dollar {

			return "", false
		}
		return p.Value, true
	case *syntax.DblQuoted:
		if p.Dollar {
			return "", false
		}
		return c.literalParts(p.Parts, result)
	case *syntax.CmdSubst:
		*result = Worst(*result, c.classifySubstStmts(p.Stmts))
		return "", false
	case *syntax.ProcSubst:
		*result = Worst(*result, c.classifySubstStmts(p.Stmts))
		return "", false
	case *syntax.ParamExp:
		c.classifyParamExp(p, result)
		return "", false
	case *syntax.ArithmExp:
		c.classifyArithmExpr(p.X, result)
		return "", false
	default:

		return "", false
	}
}

func (c *classifier) classifyParamExp(exp *syntax.ParamExp, result *Ruling) {
	if exp == nil {
		return
	}
	c.classifyArithmExpr(exp.Index, result)
	if exp.Slice != nil {
		c.classifyArithmExpr(exp.Slice.Offset, result)
		c.classifyArithmExpr(exp.Slice.Length, result)
	}
	if exp.Repl != nil {
		c.literalWord(exp.Repl.Orig, result)
		c.literalWord(exp.Repl.With, result)
	}
	if exp.Exp != nil {
		c.literalWord(exp.Exp.Word, result)
	}
}

func (c *classifier) classifyArithmExpr(expr syntax.ArithmExpr, result *Ruling) {
	switch e := expr.(type) {
	case *syntax.BinaryArithm:
		c.classifyArithmExpr(e.X, result)
		c.classifyArithmExpr(e.Y, result)
	case *syntax.UnaryArithm:
		c.classifyArithmExpr(e.X, result)
	case *syntax.ParenArithm:
		c.classifyArithmExpr(e.X, result)
	case *syntax.Word:
		c.literalWord(e, result)
	}
}

func (c *classifier) classifySubstStmts(stmts []*syntax.Stmt) Ruling {
	child := c.child()
	result := Allow()
	for _, stmt := range stmts {
		result = Worst(result, child.classifyStmt(stmt, pipeInput{}))
	}
	return result
}

var dangerousEnvAssignments = map[string]bool{
	"LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "LD_AUDIT": true,
	"DYLD_INSERT_LIBRARIES": true, "DYLD_LIBRARY_PATH": true,
	"BASH_ENV": true, "ENV": true,
	"NODE_OPTIONS": true, "RUBYOPT": true, "PERL5OPT": true, "PYTHONSTARTUP": true,
}

func dangerousAssignmentName(value string) bool {
	name, _, found := strings.Cut(value, "=")
	return found && dangerousEnvAssignments[name]
}

func (c *classifier) classifyAssign(assign *syntax.Assign) Ruling {
	if assign == nil {
		return Allow()
	}
	if assign.Array != nil || assign.Index != nil {

		ruling := Allow()
		c.classifyArithmExpr(assign.Index, &ruling)
		if assign.Array != nil {
			for _, elem := range assign.Array.Elems {
				c.classifyArithmExpr(elem.Index, &ruling)
				c.literalWord(elem.Value, &ruling)
			}
		}
		return Worst(ruling, Indeterminate(msg.T("Array or subscript assignment cannot be analyzed safely")))
	}
	result := Allow()
	if assign.Value != nil {
		if _, ok := c.literalWord(assign.Value, &result); !ok {
			result = Worst(Indeterminate(msg.T("The assignment contains dynamic substitution and cannot be analyzed safely")), result)
		}
	}
	if assign.Name != nil && dangerousEnvAssignments[assign.Name.Value] {
		result = Worst(result, Dangerous(msg.T("Assignment injects executable environment variables")))
	}
	return result
}

func (c *classifier) classifyCallExpr(cmd *syntax.CallExpr, stdin pipeInput) Ruling {
	result := Allow()
	for _, assign := range cmd.Assigns {
		result = Worst(result, c.classifyAssign(assign))
	}
	if len(cmd.Args) == 0 {
		return result
	}
	argv, provable, ruling := c.literalArgv(cmd.Args)
	if !provable && result.Risk != Forbidden && c.plainReaderCall(cmd.Args) {
		// The expansions are plain variables and the command only reads, so the
		// unknown values cannot raise the risk; classify the rest as written.
		return Worst(result, c.classifyArgv(argv, stdin))
	}
	result = Worst(result, ruling)
	if !provable || result.Risk == Forbidden {
		return result
	}

	if argv[0] != "[" && strings.ContainsAny(argv[0], "*?[") {
		return Worst(result, Indeterminate(msg.T("The command name contains wildcards")))
	}
	return Worst(result, c.classifyArgv(argv, stdin))
}

func (c *classifier) plainReaderCall(words []*syntax.Word) bool {
	var name strings.Builder
	for _, part := range words[0].Parts {
		literal, ok := part.(*syntax.Lit)
		if !ok {
			return false
		}
		name.WriteString(literal.Value)
	}
	if !pureReaders[commandName(name.String())] || strings.ContainsAny(name.String(), `/\`) {
		return false
	}
	for _, word := range words[1:] {
		if !plainExpansionWord(word) {
			return false
		}
	}
	return true
}

func (c *classifier) classifyArgv(argv []string, stdin pipeInput) Ruling {
	if c.depth > maxClassifyDepth {
		return Indeterminate(msg.T("The command is nested too deeply to analyze safely"))
	}
	if len(argv) == 0 {
		return Allow()
	}
	name := commandName(argv[0])
	args := argv[1:]
	switch name {
	case "sudo", "doas", "sudoedit":
		return c.classifySudo(name, args, stdin)
	case "su":
		return c.classifySu(args, stdin)
	case "env":
		return c.classifyEnv(args, stdin)
	}
	if wrapper, ok := execWrappers[name]; ok {
		return c.classifyWrapper(name, wrapper, args, stdin)
	}
	return c.classifySimple(argv, stdin)
}

const sudoFlagShorts = "ABbeEHiKklnPsvV"

func (c *classifier) classifySudo(name string, args []string, stdin pipeInput) Ruling {
	edit := name == "sudoedit"
	nonExec := false
	rest := []string{}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			rest = args[index+1:]
			break
		}
		if strings.HasPrefix(arg, "--") {
			option, _, attached, ok := resolveGNULongOption(arg, sudoLongOptions)
			if !ok {
				return Indeterminate(msg.Sprintf("%s contains unrecognized long options", name))
			}
			if option.name == "edit" {
				edit = true
			}
			switch option.name {
			case "list", "validate", "version", "help", "reset-timestamp", "kill":
				nonExec = true
			}
			if option.takesValue && !attached {
				index++
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			letters := arg[1:]
			for len(letters) > 0 {
				letter := letters[0]
				switch {
				case letter == 'e':
					edit = true
					letters = letters[1:]
				case strings.IndexByte(sudoValueShorts, letter) >= 0:
					if len(letters) == 1 {
						index++
					}
					letters = ""
				case strings.IndexByte(sudoFlagShorts, letter) >= 0:
					if strings.IndexByte("lvVkK", letter) >= 0 {
						nonExec = true
					}
					letters = letters[1:]
				default:
					return Indeterminate(msg.Sprintf("%s contains unrecognized options", name))
				}
			}
			continue
		}
		rest = args[index:]
		break
	}
	result := Confirm(KindSudo, msg.T("Includes privilege escalation"))
	if edit {
		for _, target := range rest {
			if isCriticalWriteTarget(target) {
				return Deny(msg.T("Editing critical system paths as root is not allowed"))
			}
		}
		return Worst(result, Dangerous(msg.T("Edit files as root")))
	}
	if len(rest) == 0 {
		if nonExec {
			return result
		}
		return Worst(result, Dangerous(msg.Sprintf("%s starts a privileged session", name)))
	}
	return Worst(result, c.child().classifyArgv(rest, stdin))
}

func (c *classifier) classifySu(args []string, stdin pipeInput) Ruling {
	result := Confirm(KindSudo, msg.T("Includes identity switching"))
	code := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			break
		}
		if arg == "-" {
			continue
		}
		if strings.HasPrefix(arg, "--") {
			option, value, attached, ok := resolveGNULongOption(arg, suLongOptions)
			if !ok {
				return Indeterminate(msg.T("su contains unrecognized long options"))
			}
			switch option.name {
			case "command", "session-command":
				if !attached && index+1 < len(args) {
					index++
					value = args[index]
				}
				code = value
			case "shell", "group", "supp-group", "whitelist-environment":
				if !attached {
					index++
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			letters := arg[1:]
			for len(letters) > 0 {
				letter := letters[0]
				switch {
				case letter == 'c':
					value := letters[1:]
					if value == "" && index+1 < len(args) {
						index++
						value = args[index]
					}
					code = value
					letters = ""
				case letter == 'l' || letter == 'm' || letter == 'p':
					letters = letters[1:]
				case letter == 's' || letter == 'g' || letter == 'G' || letter == 'w':
					if len(letters) == 1 {
						index++
					}
					letters = ""
				default:
					return Indeterminate(msg.T("su contains unrecognized options"))
				}
			}
			continue
		}

	}
	if code != "" {
		return Worst(result, c.classifyText(code))
	}
	if stdin.kind == stdinPipe || stdin.kind == stdinHeredoc {
		if !stdin.ok {
			return Worst(result, Dangerous(msg.T("The pipe hands content to an interpreter to run, and NexTerm cannot review that content")))
		}
		return Worst(result, Confirm(KindSudo, msg.T("su runs commands from standard input")), c.classifyText(stdin.text))
	}
	return Worst(result, Dangerous(msg.T("su starts an identity-switching session")))
}

func (c *classifier) classifyEnv(args []string, stdin pipeInput) Ruling {
	index := 0
	for index < len(args) {
		arg := args[index]
		if arg == "--" || arg == "-" {
			index++
			break
		}
		if strings.HasPrefix(arg, "--") {
			option, value, attached, ok := resolveGNULongOption(arg, envLongOptions)
			if !ok {
				return Indeterminate(msg.T("env contains unrecognized long options"))
			}
			if option.name == "split-string" {
				if !attached {
					index++
					if index >= len(args) {
						return Indeterminate(msg.T("The env string split result is empty"))
					}
					value = args[index]
				}
				return c.classifyEnvSplitString(value, args[index+1:])
			}
			if option.takesValue && !attached {
				index++
			}
			index++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			letters := arg[1:]
			for len(letters) > 0 {
				switch letters[0] {
				case 'i', '0', 'v':
					letters = letters[1:]
				case 'u', 'C', 'a':
					if len(letters) == 1 {
						index++
					}
					letters = ""
				case 'S':
					payload := letters[1:]
					if payload == "" {
						index++
						if index >= len(args) {
							return Indeterminate(msg.T("The env string split result is empty"))
						}
						payload = args[index]
					}
					return c.classifyEnvSplitString(payload, args[index+1:])
				default:
					return Indeterminate(msg.T("env contains unrecognized options"))
				}
			}
			index++
			continue
		}
		if isAssignment(arg) {
			if dangerousAssignmentName(arg) {
				return Dangerous(msg.T("Assignment injects executable environment variables"))
			}
			index++
			continue
		}
		break
	}
	rest := args[index:]
	if len(rest) == 0 {

		return Allow()
	}
	return c.child().classifyArgv(rest, stdin)
}

func (c *classifier) classifyEnvSplitString(payload string, rest []string) Ruling {
	payload = strings.ReplaceAll(payload, "\\_", " ")
	for _, extra := range rest {
		payload += " " + quoteShellToken(extra)
	}
	return Worst(Confirm(KindUnknown, msg.T("env split-and-run string requires confirmation")), c.classifyText(payload))
}

func isAssignment(value string) bool {
	index := strings.IndexByte(value, '=')
	if index <= 0 {
		return false
	}
	for i, r := range value[:index] {
		if !(r == '_' || unicode.IsLetter(r) || i > 0 && unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

func commandName(value string) string {
	return strings.ToLower(filepath.Base(strings.ReplaceAll(value, "\\", "/")))
}

func isInterpreter(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "ksh", "dash", "fish", "python", "python2", "python3", "node", "nodejs", "deno", "bun", "perl", "ruby", "php", "lua", "osascript", "powershell", "pwsh", "cmd", "cmd.exe":
		return true
	default:
		return false
	}
}

func isShellInterpreter(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "ksh", "dash", "fish":
		return true
	default:
		return false
	}
}

const interpreterCodeLetters = "ceErp"

func (c *classifier) classifySimple(argv []string, stdin pipeInput) Ruling {
	name := commandName(argv[0])
	args := argv[1:]
	if isInterpreter(name) {
		return c.classifyInterpreter(name, args, stdin)
	}
	if ruling, ok := forbiddenCommand(name, args); ok {
		return ruling
	}
	if ruling, ok := dangerousCommand(name, args); ok {
		return ruling
	}
	if matchDangerRule(strings.Join(argv, " "), c.rules) {
		return CustomRuleHit(msg.T("Matches a custom dangerous rule"))
	}
	if ruling, ok := classifyStateChangingBuiltins(name, args); ok {
		return ruling
	}
	switch name {
	case "rm", "rmdir", "mv", "cp", "dd", "mkfs", "mkfs.ext4", "mkfs.xfs", "shred", "truncate":
		if writesCriticalTarget(name, args) {
			return Deny(msg.T("Writing to critical system paths is not allowed"))
		}
		return Confirm(KindWriteFS, msg.T("File system write operation"))
	case "touch", "mkdir", "install", "ln", "unlink", "tee":
		if writesCriticalTarget(name, args) {
			return Deny(msg.T("Writing to critical system paths is not allowed"))
		}
		return Confirm(KindWriteFS, msg.T("File system write operation"))
	case "reboot", "shutdown", "poweroff", "halt":
		return Dangerous(msg.T("System shutdown or restart"))
	case "init", "telinit":
		if containsAny(args, "0", "6") {
			return Dangerous(msg.T("System shutdown or restart"))
		}
		return Confirm(KindService, msg.T("System runlevel changes"))
	case "systemctl", "service", "rc-service", "launchctl", "sc", "net", "ufw", "firewall-cmd", "iptables", "nft":
		return classifyService(name, args)
	case "apt", "apt-get", "yum", "dnf", "zypper", "pacman", "dpkg", "rpm", "apk", "brew", "choco", "winget":
		return classifyPackage(args)
	case "kill", "pkill", "killall":
		return Dangerous(msg.T("Process termination"))
	case "chmod", "chown", "chgrp", "chattr", "setfacl":
		return Confirm(KindPermission, msg.T("Permission or account changes"))
	case "useradd", "userdel", "usermod", "passwd":
		return Dangerous(msg.T("Account changes"))
	case "crontab":
		return classifyCrontab(args)
	case "docker", "podman":
		return c.classifyDocker(args, stdin)
	case "kubectl":
		return c.classifyKubectl(args, stdin)
	case "git":
		return c.classifyGit(args)
	case "redis-cli", "valkey-cli":
		result := classifyRedis(args)
		if stdin.kind == stdinFile && !stdin.empty {
			return Worst(result, Dangerous(msg.T("Redis client runs a redirected command file whose content cannot be verified")))
		}
		if stdin.kind == stdinPipe || stdin.kind == stdinHeredoc {

			if !stdin.ok {
				return Worst(result, Dangerous(msg.T("The pipe hands content to an interpreter to run, and NexTerm cannot review that content")))
			}
			result = Worst(result, Confirm(KindUnknown, msg.T("Redis client runs commands from standard input")))
			for _, line := range strings.Split(stdin.text, "\n") {
				if fields := strings.Fields(line); len(fields) > 0 {
					result = Worst(result, classifyRedis(fields))
				}
			}
		}
		return result
	case "mysql", "mariadb", "psql":
		return c.classifyDatabaseClient(name, args, stdin)
	case "sed":
		return classifySed(argv[0], args)
	case "awk", "gawk", "mawk":
		return ConfirmProgram(programKey(argv[0]), msg.T("awk programs can run system commands or write files"))
	case "ed", "vim", "vi", "nano", "emacs":
		return Confirm(KindUnknown, msg.T("Editors can modify files or run commands"))
	case "hostnamectl", "timedatectl", "localectl":
		return classifySystemSetting(args)
	case "mount":
		return classifyMount(args)
	case "nginx":
		return classifyNginx(argv[0], args)
	case "pip", "pip3", "npm", "pnpm", "yarn":
		return classifyLanguagePackage(argv[0], name, args)
	case "go":
		return classifyGoTool(argv[0], args)
	case "find":
		return c.classifyFind(args)
	case "tar":
		return c.classifyTar(args)
	case "gzip", "gunzip", "bzip2", "xz", "zip":
		return Confirm(KindWriteFS, msg.T("Archive tools may modify files"))
	case "unzip":
		if containsAny(args, "-l", "-Z", "--list") {
			return Allow()
		}
		return Confirm(KindWriteFS, msg.T("Extraction writes files"))
	case "curl", "wget":
		return classifyDownload(name, args)
	case "nc", "ncat", "netcat", "socat":
		for _, arg := range args {
			lower := strings.ToLower(arg)
			if lower == "--exec" || strings.HasPrefix(lower, "--exec=") || lower == "--sh-exec" || strings.HasPrefix(lower, "--sh-exec=") || lower == "--lua-exec" || strings.HasPrefix(lower, "--lua-exec=") {
				return Dangerous(msg.T("Network tool runs a command"))
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsAny(arg[1:], "ec") {

				return Dangerous(msg.T("Network tool runs a command"))
			}
			if strings.HasPrefix(lower, "exec:") || strings.HasPrefix(lower, "system:") || strings.HasPrefix(lower, "shell") {
				return Dangerous(msg.T("Network tool runs a command"))
			}
		}
		return ConfirmProgram(programKey(argv[0]), msg.T("Network tools can send and receive arbitrary data"))
	case "ssh":
		return c.classifySSH(args)
	case "scp", "sftp", "rsync":
		return c.classifyRemoteTransfer(name, args)
	case "make", "gmake", "nmake", "bmake":
		return classifyMake(args)
	case "ninja":
		return classifyNinja(args)
	case "cmake":
		if containsAny(args, "--build", "--install") {
			return Dangerous(msg.T("cmake runs build or install scripts whose content cannot be verified"))
		}
		return Confirm(KindWriteFS, msg.T("cmake generates build files"))
	case "alias":
		if len(args) == 0 {
			return Allow()
		}

		return Dangerous(msg.T("An alias definition would make later commands impossible to review"))
	case "unalias":
		return Dangerous(msg.T("Deleting an alias changes command resolution"))
	}
	if flag, ok := programRunningFlag(name, args); ok {
		return Dangerous(msg.Sprintf("%s: the %s option runs arbitrary programs", name, flag))
	}
	if safeFirstToken[name] {
		return Allow()
	}
	if stdin.kind == stdinPipe || stdin.kind == stdinHeredoc {
		return Indeterminate(msg.T("The piped input goes into an unrecognized command and cannot be analyzed safely"))
	}
	if versionQuery(args) && !strings.ContainsAny(argv[0], `/\`) {
		return Allow()
	}
	return ConfirmProgram(programKey(argv[0]), msg.Sprintf("NexTerm has no %s rule, so it cannot be determined whether it modifies the system", name))
}

var safeFirstToken = func() map[string]bool {
	values := strings.Fields(`ls ll pwd cat head tail tac nl grep egrep fgrep rg cut sort uniq wc stat file tree diff comm jq xxd hexdump od strings ps pidof df du free vmstat iostat lscpu lsblk uname whoami id hostname uptime date cal env printenv which whereis type echo printf dmesg journalctl ss netstat ip ifconfig arp route ping traceroute dig nslookup host lsof top htop atop sar w who last history md5sum sha1sum sha256sum zcat zipinfo basename dirname readlink realpath getent ulimit tput resize lsb_release arch nproc test [ findmnt lsmod lspci lsusb true false sleep clear select show describe desc explain cd pushd popd tr base64 base32 seq shuf export unset readonly`)
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}()

func (c *classifier) classifyInterpreter(name string, args []string, stdin pipeInput) Ruling {
	if stdin.kind == stdinNone && interpreterVersionQuery(name, args) {
		return Allow()
	}
	shell := isShellInterpreter(name)
	var codes []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if shell {
			switch {
			case arg == "-c":
				if i+1 < len(args) {
					codes = append(codes, args[i+1])
				}
			case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.IndexByte(arg[1:], 'c') >= 0:

				position := strings.IndexByte(arg[1:], 'c')
				if remainder := arg[position+2:]; remainder != "" {
					codes = append(codes, remainder)
				}
				if i+1 < len(args) {
					codes = append(codes, args[i+1])
				}
			}
			continue
		}
		lower := strings.ToLower(arg)
		switch {
		case arg == "-c" || arg == "-e" || arg == "-E" || arg == "-r" || arg == "-p" || strings.EqualFold(arg, "-Command") || arg == "/c" || arg == "--eval" || arg == "--command" || arg == "--execute":
			if i+1 < len(args) {
				codes = append(codes, args[i+1])
			}
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--"):
			letters := arg[1:]
			for len(letters) > 0 {
				if strings.IndexByte(interpreterCodeLetters, letters[0]) >= 0 {
					codes = append(codes, letters[1:])
					letters = ""
					continue
				}
				letters = letters[1:]
			}
		case strings.HasPrefix(lower, "--eval=") || strings.HasPrefix(lower, "--command=") || strings.HasPrefix(lower, "--execute="):
			codes = append(codes, arg[strings.Index(arg, "=")+1:])
		}
	}
	if len(codes) > 0 {
		if shell {
			result := Confirm(KindUnknown, msg.T("Runs scripts or interpreter code"))
			for _, code := range codes {
				result = Worst(result, c.classifyText(code))
			}
			return result
		}
		return Worst(Dangerous(msg.T("The interpreter runs arbitrary code inline")), dangerousInterpreterText(strings.Join(codes, " "), c.rules))
	}
	if stdin.kind != stdinNone {
		if stdin.kind == stdinFile {
			return Dangerous(msg.Sprintf("%s runs code from a file whose content cannot be verified", name))
		}
		if !stdin.ok {
			return Dangerous(msg.T("The pipe hands content to an interpreter to run, and NexTerm cannot review that content"))
		}
		if shell {
			return Worst(Confirm(KindUnknown, msg.T("Runs scripts or interpreter code")), c.classifyText(stdin.text))
		}
		return Dangerous(msg.Sprintf("%s runs code from standard input", name))
	}
	for _, arg := range args {
		if arg == "-" {
			return Dangerous(msg.Sprintf("%s runs code from standard input", name))
		}
		if !strings.HasPrefix(arg, "-") {
			return Confirm(KindUnknown, msg.T("Runs scripts or interpreter code"))
		}
	}
	return Dangerous(msg.T("Opens an interpreter that can run arbitrary code"))
}

func dangerousInterpreterText(value string, rules []string) Ruling {
	if matchDangerRule(value, rules) {
		return CustomRuleHit(msg.T("The interpreter code contains dangerous operations"))
	}
	if containsDestructiveText(value) {
		return Dangerous(msg.T("The interpreter code contains dangerous operations"))
	}
	return Allow()
}

func containsDestructiveText(value string) bool {
	lower := strings.ToLower(strings.ReplaceAll(value, " ", ""))
	for _, text := range []string{"rm-rf/", "remove-item-force", "remove-item-recurse", "rmtree(\"/", "rmsync(\"/", "dropdatabase", "flushall"} {
		if strings.Contains(lower, text) {
			return true
		}
	}
	return false
}

func (c *classifier) classifyDatabaseClient(name string, args []string, stdin pipeInput) Ruling {
	result := Confirm(KindDBWrite, msg.T("Database clients may modify data"))
	var payloads []string
	if stdin.kind == stdinFile && !stdin.empty {
		return Dangerous(msg.T("The database client runs a redirected SQL file"))
	}
	if stdin.kind == stdinPipe || stdin.kind == stdinHeredoc {

		if !stdin.ok {
			return Dangerous(msg.T("The pipe hands content to an interpreter to run, and NexTerm cannot review that content"))
		}
		result = Worst(result, ClassifySQL(stdin.text, c.rules))
	}
	for i, arg := range args {
		if name == "psql" && (arg == "-f" || arg == "--file") {
			return Dangerous(msg.T("psql runs a SQL file whose content cannot be verified"))
		}
		payload := ""
		switch {
		case (arg == "-e" && name != "psql") || (arg == "-c" && name == "psql") || arg == "--execute" || arg == "--command":
			if i+1 < len(args) {
				payload = args[i+1]
			}
		case arg == "--init-command" && name != "psql":
			if i+1 < len(args) {
				payload = args[i+1]
			}
		case strings.HasPrefix(arg, "--execute="):
			payload = strings.TrimPrefix(arg, "--execute=")
		case strings.HasPrefix(arg, "--command="):
			payload = strings.TrimPrefix(arg, "--command=")
		case name != "psql" && strings.HasPrefix(arg, "--init-command="):
			payload = strings.TrimPrefix(arg, "--init-command=")
		case name != "psql" && strings.HasPrefix(arg, "-e") && len(arg) > 2:
			payload = arg[2:]
		case name == "psql" && strings.HasPrefix(arg, "-c") && len(arg) > 2:
			payload = arg[2:]
		}
		if payload == "" {
			flag := byte('e')
			if name == "psql" {
				flag = 'c'
			}
			if value, ok := shortOptionValue(arg, flag); ok {
				if value != "" {
					payload = value
				} else if i+1 < len(args) {
					payload = args[i+1]
				}
			}
		}
		if payload != "" {
			payloads = append(payloads, payload)
			result = Worst(result, classifyDatabaseMetaCommand(name, payload, c))
			result = Worst(result, ClassifySQL(payload, c.rules))
		}
	}
	if stdin.kind == stdinNone && len(payloads) > 0 && dbClientReadOnly(name, args) {
		readOnly := Allow()
		for _, payload := range payloads {
			if strings.Contains(payload, `\`) {
				return result
			}
			readOnly = Worst(readOnly, classifyDatabaseMetaCommand(name, payload, c), ClassifySQL(payload, c.rules))
		}
		if readOnly.Risk == Safe {
			return readOnly
		}
	}
	return result
}

func classifyDatabaseMetaCommand(name, payload string, c *classifier) Ruling {
	if name == "psql" {
		trimmed := strings.TrimSpace(payload)
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(trimmed, `\!`):
			return Worst(Dangerous(msg.T("psql runs shell escape commands")), c.classifyText(strings.TrimSpace(trimmed[2:])))
		case strings.HasPrefix(lower, `\i`) || strings.HasPrefix(lower, `\include`):
			return Dangerous(msg.T("psql runs a SQL file whose content cannot be verified"))
		}
		return Allow()
	}
	for _, statement := range strings.Split(payload, ";") {
		trimmed := strings.TrimSpace(statement)
		lower := strings.ToLower(trimmed)
		switch {
		case lower == "source" || strings.HasPrefix(lower, "source ") || strings.HasPrefix(trimmed, `\.`):
			return Dangerous(msg.T("mysql runs a SQL file whose content cannot be verified"))
		case lower == "system" || strings.HasPrefix(lower, "system "):
			return Worst(Dangerous(msg.T("mysql runs shell escape commands")), c.classifyText(strings.TrimSpace(trimmed[len("system"):])))
		}
	}
	return Allow()
}

func forbiddenCommand(name string, args []string) (Ruling, bool) {
	if strings.HasPrefix(name, "mkfs") {
		return Deny(msg.T("Formatting file systems is not allowed")), true
	}
	if name == "rm" {
		recursive := false
		for _, arg := range args {
			if strings.HasPrefix(arg, "-") && (strings.Contains(arg, "r") || strings.Contains(arg, "R")) {
				recursive = true
			}
		}
		for _, arg := range args {
			if recursive && isCriticalRoot(arg) {
				return Deny(msg.T("Recursively deleting the system root or critical directories is not allowed")), true
			}
		}
	}
	if name == "dd" {
		for _, arg := range args {
			if strings.HasPrefix(arg, "of=") && isBlockDevice(strings.TrimPrefix(arg, "of=")) {
				return Deny(msg.T("Overwriting block devices directly is not allowed")), true
			}
		}
	}
	return Ruling{}, false
}

func dangerousCommand(name string, args []string) (Ruling, bool) {
	if name == "chmod" && containsAny(args, "-R", "--recursive") && containsAny(args, "777", "0777", "a+rwx", "ugo+rwx", "7777") {
		for _, arg := range args {
			if isCriticalRoot(arg) {
				return Dangerous(msg.T("Recursively opening up permissions on critical directories")), true
			}
		}
	}
	return Ruling{}, false
}

func isCriticalRoot(value string) bool {
	value = strings.TrimSpace(strings.Trim(value, "'\""))
	for strings.HasPrefix(value, "-") {
		return false
	}
	value = strings.TrimRight(value, "/")
	if value == "" || value == "~" || value == "$HOME" || value == "${HOME}" {
		return true
	}
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "$HOME/") || strings.HasPrefix(value, "${HOME}/") {
		return true
	}
	if strings.HasPrefix(value, "~") && !strings.Contains(value, "/") {
		return true
	}
	normalized := strings.ToLower(strings.ReplaceAll(value, "\\", "/"))
	if strings.HasPrefix(normalized, "c:/users") || normalized == "c:" || normalized == "c:/" {
		return true
	}
	if strings.HasPrefix(value, "/") {
		value = path.Clean(value)
	}
	switch value {
	case "/", "/*", "/~", "/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/root", "/home", "/sbin", "/sys", "/usr", "/var", "/Users", "C:", "c:":
		return true
	default:
		return strings.HasPrefix(value, "/home/") || strings.HasPrefix(value, "/root/") || strings.HasPrefix(value, "/Users/")
	}
}

func isCriticalWriteTarget(value string) bool {
	target := strings.ToLower(strings.ReplaceAll(strings.Trim(strings.TrimSpace(value), "'\""), "\\", "/"))
	if target == "" {
		return false
	}
	if strings.HasPrefix(target, "/") {
		target = path.Clean(target)
	}
	for _, prefix := range []string{
		"/etc/cron", "/var/spool/cron", "/etc/sudoers", "/etc/shadow", "/etc/passwd", "/etc/ssh", "/etc/ld.so.preload",
		"/etc/systemd/system", "/etc/profile", "/etc/bash.bashrc", "/etc/zsh",
	} {
		if strings.HasPrefix(target, prefix) {
			return true
		}
	}
	return strings.Contains(target, "authorized_keys") || strings.Contains(target, "/.ssh/")
}

func isBlockDevice(value string) bool {
	value = path.Clean(strings.Trim(value, "'\""))
	for _, prefix := range []string{"/dev/sd", "/dev/hd", "/dev/nvme", "/dev/mapper/", "/dev/vd", "/dev/xvd", "/dev/disk", "/dev/rdisk"} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func writesCriticalTarget(name string, args []string) bool {
	valueFlags := map[string]bool{
		"-t": true, "--target-directory": true, "-s": true, "--size": true, "-n": true,
		"-m": true, "-o": true, "-g": true, "-d": true, "-S": true, "--suffix": true,
	}
	var positionals []string
	skip := false
	for _, arg := range args {
		if skip {
			skip = false
			continue
		}
		if arg == "--" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			if valueFlags[arg] {
				skip = true
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	var targets []string
	switch name {
	case "dd":
		for _, arg := range args {
			if strings.HasPrefix(arg, "of=") {
				targets = append(targets, strings.TrimPrefix(arg, "of="))
			}
		}
	case "cp", "mv", "install", "ln":
		if len(positionals) > 0 {
			targets = append(targets, positionals[len(positionals)-1])
		}
		for index, arg := range args {
			if (arg == "-t" || arg == "--target-directory") && index+1 < len(args) {
				targets = append(targets, args[index+1])
			}
			if strings.HasPrefix(arg, "--target-directory=") {
				targets = append(targets, strings.TrimPrefix(arg, "--target-directory="))
			}
		}
	case "rm", "rmdir", "unlink", "tee", "truncate", "shred":
		targets = append(targets, positionals...)
	default:
		return false
	}
	for _, target := range targets {
		if isCriticalWriteTarget(target) {
			return true
		}
	}
	return false
}

func (c *classifier) classifyFind(args []string) Ruling {
	result := Allow()
	writeAction := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch arg {
		case "-delete":
			return Dangerous(msg.T("find -delete deletes recursively"))
		case "-fprint", "-fprint0", "-fprintf", "-fls":
			writeAction = true
		case "-exec", "-execdir", "-ok", "-okdir":
			writeAction = true
			end := len(args)
			for scan := index + 1; scan < len(args); scan++ {
				if args[scan] == ";" || args[scan] == "+" {
					end = scan
					break
				}
			}
			if index+1 < end {
				result = Worst(result, Dangerous(msg.T("find runs external commands")), c.classifyText(strings.Join(args[index+1:end], " ")))
			}
			index = end
		}
	}
	if writeAction {
		return Worst(result, Confirm(KindWriteFS, msg.T("find contains write or execute actions")))
	}
	return result
}

func classifyCrontab(args []string) Ruling {
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "-l":
			return Allow()
		case "-u", "-s":
			index++
		case "-i":
		case "-r", "-e":
			return Dangerous(msg.T("crontab changes scheduled tasks"))
		default:
			return Dangerous(msg.T("crontab installs scheduled tasks"))
		}
	}
	return Dangerous(msg.T("crontab installs scheduled tasks from standard input"))
}

const sshValueShorts = "BbcDeEFIiJLlmOoPpQRSWw"
const sshFlagShorts = "46ACfGgKkMNnqstTVvXxYy"

func (c *classifier) classifySSH(args []string) Ruling {
	result := Confirm(KindUnknown, msg.T("Remote transfer or execution requires confirmation"))
	index := 0
	for index < len(args) && strings.HasPrefix(args[index], "-") {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if strings.HasPrefix(arg, "--") {

			return Worst(result, Indeterminate(msg.T("ssh contains unrecognized long options")))
		}
		index++
		letters := arg[1:]
		for len(letters) > 0 {
			letter := letters[0]
			switch {
			case letter == 'o':
				value := letters[1:]
				if value == "" {
					if index < len(args) {
						value = args[index]
						index++
					}
				}
				if value != "" {
					result = Worst(result, c.classifySSHConfigValue(value))
				}
				letters = ""
			case strings.IndexByte(sshValueShorts, letter) >= 0:
				if len(letters) == 1 && index < len(args) {
					index++
				}
				letters = ""
			case strings.IndexByte(sshFlagShorts, letter) >= 0:
				letters = letters[1:]
			default:
				return Worst(result, Indeterminate(msg.T("ssh contains unrecognized options")))
			}
		}
	}
	if index >= len(args) {
		return result
	}
	index++
	if index >= len(args) {
		return result
	}

	return Worst(result, c.classifyText(strings.Join(args[index:], " ")))
}

func (c *classifier) classifySSHConfigValue(value string) Ruling {
	value = strings.TrimSpace(value)
	separator := strings.IndexAny(value, "= \t")
	if separator < 0 {
		return Allow()
	}
	key := strings.TrimSpace(value[:separator])
	command := strings.TrimSpace(value[separator+1:])
	command = strings.TrimSpace(strings.TrimPrefix(command, "="))
	switch strings.ToLower(key) {
	case "proxycommand", "localcommand", "remotecommand", "knownhostscommand", "xauthlocation":
		if command == "" || strings.EqualFold(command, "none") {
			return Allow()
		}
		return Worst(Dangerous(msg.T("An ssh option runs local or remote commands")), c.classifyText(command))
	case "include":

		return Dangerous(msg.T("ssh Include pulls in a config file whose content cannot be verified"))
	}
	return Allow()
}

const makeValueShorts = "CjloW"
const makeFlagShorts = "eiknqswBdprR"

func classifyMake(args []string) Ruling {
	file := ""
	sawTouch := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, value, attached := strings.Cut(arg[2:], "=")
			switch name {
			case "file", "makefile":
				if !attached && index+1 < len(args) {
					value = args[index+1]
					index++
				}
				file = value
			case "eval":

				return Dangerous(msg.T("make --eval runs inline code"))
			case "directory", "include-dir", "jobs", "load-average", "old-file", "assume-old", "what-if", "assume-new":
				if !attached {
					index++
				}
			case "touch":
				sawTouch = true
			case "just-print", "dry-run", "recon", "question", "no-print-directory", "warn-undefined-variables", "no-builtin-rules", "no-builtin-variables", "environment-overrides", "ignore-errors", "keep-going", "silent", "quiet", "always-make", "print-directory", "debug", "print-data-base", "trace", "help", "version":
			default:
				return Indeterminate(msg.T("make contains unrecognized long options"))
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			letters := arg[1:]
			for len(letters) > 0 {
				letter := letters[0]
				switch {
				case letter == 'f':
					value := letters[1:]
					if value == "" && index+1 < len(args) {
						value = args[index+1]
						index++
					}
					file = value
					letters = ""
				case letter == 't':
					sawTouch = true
					letters = letters[1:]
				case strings.IndexByte(makeValueShorts, letter) >= 0:
					if len(letters) == 1 && index+1 < len(args) {
						index++
					}
					letters = ""
				case strings.IndexByte(makeFlagShorts, letter) >= 0:
					letters = letters[1:]
				default:
					return Indeterminate(msg.T("make contains unrecognized options"))
				}
			}
			continue
		}

	}
	if file != "" {
		if sawTouch {
			return Confirm(KindWriteFS, msg.T("make -t only updates file timestamps and does not run recipes"))
		}
		return Confirm(KindUnknown, msg.T("Run Makefile recipes"))
	}
	return Dangerous(msg.T("make runs Makefile recipes whose content cannot be verified"))
}

func classifyNinja(args []string) Ruling {
	file := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			switch arg {
			case "-f", "--file":
				if index+1 < len(args) {
					file = args[index+1]
					index++
				}
			case "-t", "--tool":
				if index+1 < len(args) {
					if args[index+1] == "clean" {
						return Confirm(KindWriteFS, msg.T("ninja -t clean deletes build artifacts"))
					}
					return Confirm(KindUnknown, msg.T("ninja runs a subtool"))
				}
			case "-C", "-j", "-l", "-k", "-d", "-w":
				index++
			case "-n", "--dry-run", "-v", "--verbose", "--version":
			default:
				return Indeterminate(msg.T("ninja contains unrecognized options"))
			}
			continue
		}

	}
	if file != "" {
		return Confirm(KindUnknown, msg.T("Run ninja build rules"))
	}
	return Dangerous(msg.T("ninja runs build.ninja rules whose content cannot be verified"))
}

func (c *classifier) classifyRemoteTransfer(name string, args []string) Ruling {
	result := Confirm(KindUnknown, msg.T("Remote transfer or execution requires confirmation"))
	external := func(kind, value string) Ruling {
		return Worst(Confirm(KindUnknown, kind), c.classifyText(value))
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			break
		}
		lower := strings.ToLower(arg)
		switch {
		case name != "rsync" && arg == "-o":
			if index+1 < len(args) {
				result = Worst(result, c.classifySSHConfigValue(args[index+1]))
				index++
			}
		case name != "rsync" && strings.HasPrefix(arg, "-o") && len(arg) > 2:
			result = Worst(result, c.classifySSHConfigValue(arg[2:]))
		case name == "scp" && (arg == "-S" || strings.HasPrefix(arg, "-S") && len(arg) > 2):
			value := arg[2:]
			if value == "" && index+1 < len(args) {
				value = args[index+1]
				index++
			}
			if value != "" {
				result = Worst(result, external(msg.T("scp replaces the transfer program"), value))
			}
		case name == "sftp" && (arg == "-b" || strings.HasPrefix(arg, "-b") && len(arg) > 2):
			return Dangerous(msg.T("sftp runs a batch file whose content cannot be verified"))
		case name == "sftp" && (arg == "-D" || strings.HasPrefix(arg, "-D") && len(arg) > 2):
			value := arg[2:]
			if value == "" && index+1 < len(args) {
				value = args[index+1]
				index++
			}
			if value != "" {
				result = Worst(result, external(msg.T("sftp runs a server program directly"), value))
			}
		case name == "rsync" && (arg == "-e" || lower == "--rsh"):
			if index+1 < len(args) {
				result = Worst(result, external(msg.T("rsync runs a transfer shell"), args[index+1]))
				index++
			}
		case name == "rsync" && strings.HasPrefix(arg, "-e") && len(arg) > 2:
			result = Worst(result, external(msg.T("rsync runs a transfer shell"), arg[2:]))
		case name == "rsync" && strings.HasPrefix(lower, "--rsh="):
			result = Worst(result, external(msg.T("rsync runs a transfer shell"), arg[len("--rsh="):]))
		case name == "rsync" && lower == "--rsync-path":
			if index+1 < len(args) {
				result = Worst(result, external(msg.T("rsync runs a remote program"), args[index+1]))
				index++
			}
		case name == "rsync" && strings.HasPrefix(lower, "--rsync-path="):
			result = Worst(result, external(msg.T("rsync runs a remote program"), arg[len("--rsync-path="):]))
		}
	}
	return result
}

func classifyService(name string, args []string) Ruling {
	if name == "systemctl" {
		index := 0
		sawFailed := false
		for index < len(args) && strings.HasPrefix(args[index], "-") {
			arg := args[index]
			if arg == "--" {
				index++
				break
			}
			if strings.HasPrefix(arg, "--") {
				option, _, attached, ok := resolveGNULongOption(arg, systemctlLongOptions)
				if !ok {
					return Indeterminate(msg.T("systemctl contains unrecognized global options"))
				}
				index++
				if option.name == "failed" {
					sawFailed = true
				}
				if option.takesValue && !attached {
					index++
				}
				continue
			}
			letters := arg[1:]
			for len(letters) > 0 {
				switch letters[0] {
				case 'H', 'M', 't', 'o':
					if len(letters) == 1 {
						index++
					}
					letters = ""
				default:
					return Indeterminate(msg.T("systemctl contains unrecognized global options"))
				}
			}
			index++
		}
		if index >= len(args) {
			if sawFailed {
				return Allow()
			}
			return Confirm(KindService, msg.T("Service or firewall configuration changes"))
		}
		switch args[index] {
		case "status", "show", "list-units", "list-unit-files", "is-active", "is-enabled", "list-dependencies", "cat":
			return Allow()
		case "stop", "mask", "kill", "isolate", "poweroff", "reboot", "halt":
			return Dangerous(msg.T("System service stop or isolation"))
		}
	}
	if name == "service" && len(args) > 1 && args[1] == "status" {
		return Allow()
	}
	return Confirm(KindService, msg.T("Service or firewall configuration changes"))
}

func classifyPackage(args []string) Ruling {
	if len(args) > 0 {
		switch args[0] {
		case "list", "search", "info", "show", "outdated", "--version", "version":
			return Allow()
		}
	}
	return Confirm(KindPackage, msg.T("Package management operations"))
}

var dockerValueGlobals = []string{"host", "config", "context", "log-level", "tlscacert", "tlscert", "tlskey"}

var dockerFlagGlobals = []string{"version", "help"}

func dockerGlobalEnd(args []string) (int, bool) {
	index := 0
	for index < len(args) && strings.HasPrefix(args[index], "-") {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, _, attached := strings.Cut(arg[2:], "=")
			switch {
			case containsString(dockerValueGlobals, name):
				if !attached {
					index++
				}
			case containsString(dockerFlagGlobals, name):
			default:
				return index, false
			}
			index++
			continue
		}
		if arg == "-H" {
			index += 2
			continue
		}
		return index, false
	}
	return index, true
}

func (c *classifier) classifyDocker(args []string, stdin pipeInput) Ruling {
	if len(args) == 0 {
		return Confirm(KindUnknown, msg.T("The docker subcommand is ambiguous"))
	}
	index, ok := dockerGlobalEnd(args)
	if !ok {
		return Indeterminate(msg.T("docker contains unrecognized global options"))
	}
	if index >= len(args) {
		return Allow(msg.T("docker global info query"))
	}
	sub := strings.ToLower(args[index])
	rest := args[index+1:]
	switch sub {
	case "ps", "images", "logs", "inspect", "version", "info", "port", "top", "diff":
		return Allow()
	case "stats":
		if containsAny(rest, "--no-stream") {
			return Allow()
		}
		return Confirm(KindUnknown, msg.T("Continuously reading Docker stats requires confirmation"))
	case "exec":
		result := Confirm(KindDockerMutate, msg.T("Run commands inside a container"))
		if commandIndex, ok := dockerExecCommandIndex(rest); !ok {
			return Worst(result, Indeterminate(msg.T("docker exec contains unrecognized options")))
		} else if commandIndex < len(rest) {
			result = Worst(result, c.child().classifyArgv(rest[commandIndex:], stdin))
		}
		return result
	case "run", "create", "start", "stop", "restart", "rm", "kill", "pause", "unpause", "rename", "update", "cp", "commit", "import", "load", "pull", "push", "build", "tag", "rmi", "save", "attach":
		return Confirm(KindDockerMutate, msg.T("Docker resource change"))
	case "prune":
		return Dangerous(msg.T("Docker cleanup deletes resources"))
	case "system", "container", "image", "volume", "network", "compose", "builder", "buildx":
		if len(rest) == 0 {
			return Confirm(KindDockerMutate, msg.T("Docker resource operation"))
		}
		nested := strings.ToLower(rest[0])
		switch nested {
		case "ls", "inspect", "ps", "config", "logs", "version", "df", "top", "history":
			return Allow()
		case "prune":
			return Dangerous(msg.T("Docker cleanup deletes resources"))
		case "exec", "run":
			return c.classifyDocker(append([]string{nested}, rest[1:]...), stdin)
		default:
			return Confirm(KindDockerMutate, msg.T("Docker resource change"))
		}
	default:
		return Confirm(KindUnknown, msg.T("Unknown Docker subcommand"))
	}
}

func dockerExecCommandIndex(args []string) (int, bool) {
	index := 0
	sawContainer := false
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			if !sawContainer {
				sawContainer = true
				index++
				continue
			}
			break
		}
		index++
		if strings.HasPrefix(arg, "--") {
			name, _, attached := strings.Cut(arg[2:], "=")
			switch name {
			case "env", "env-file", "user", "workdir", "detach-keys":
				if !attached {
					index++
				}
			case "detach", "interactive", "tty", "privileged":
			default:
				return index, false
			}
			continue
		}
		letters := arg[1:]
		for len(letters) > 0 {
			switch letters[0] {
			case 'e', 'u', 'w':
				if len(letters) == 1 {
					index++
				}
				letters = ""
			case 'd', 'i', 't':
				letters = letters[1:]
			default:
				return index, false
			}
		}
	}
	if !sawContainer {
		return index, false
	}
	return index, true
}

var kubectlValueGlobals = []string{"as", "as-group", "as-uid", "cache-dir", "certificate-authority", "client-certificate", "client-key", "cluster", "context", "kubeconfig", "namespace", "password", "profile", "profile-output", "request-timeout", "server", "tls-server-name", "token", "user", "username", "log-backtrace-at", "log-dir", "log-file", "log-file-max-size", "log-flush-frequency", "vmodule", "v"}

var kubectlFlagGlobals = []string{"disable-compression", "insecure-skip-tls-verify", "match-server-version", "warnings-as-errors", "add-dir-header", "alsologtostderr", "logtostderr", "one-output", "skip-headers", "skip-log-headers"}

func kubectlGlobalEnd(args []string) (int, bool) {
	index := 0
	for index < len(args) && strings.HasPrefix(args[index], "-") {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, _, attached := strings.Cut(arg[2:], "=")
			switch {
			case containsString(kubectlValueGlobals, name):
				if !attached {
					index++
				}
			case containsString(kubectlFlagGlobals, name):
			default:
				return index, false
			}
			index++
			continue
		}
		letters := arg[1:]
		for len(letters) > 0 {
			switch letters[0] {
			case 'n', 's', 'v':
				if len(letters) == 1 {
					index++
				}
				letters = ""
			default:
				return index, false
			}
		}
		index++
	}
	return index, true
}

func kubectlExecLongOption(name string) (gnuLongOption, bool) {
	for _, option := range kubectlExecLongOptions {
		if option.name == name {
			return option, true
		}
	}
	return gnuLongOption{}, false
}

func kubectlExecOptions(args []string, index int) (int, bool) {
	for index < len(args) && strings.HasPrefix(args[index], "-") && args[index] != "-" {
		arg := args[index]
		if arg == "--" {
			return index, true
		}
		if strings.HasPrefix(arg, "--") {
			name, _, attached := strings.Cut(arg[2:], "=")
			option, ok := kubectlExecLongOption(name)
			if !ok {
				return index, false
			}
			index++
			if option.takesValue && !attached {
				index++
			}
			continue
		}
		letters := arg[1:]
		for len(letters) > 0 {
			switch letters[0] {
			case 'c', 'n':
				if len(letters) == 1 {
					index++
				}
				letters = ""
			case 'i', 't', 'q':
				letters = letters[1:]
			default:
				return index, false
			}
		}
		index++
	}
	return index, true
}

func (c *classifier) classifyKubectl(args []string, stdin pipeInput) Ruling {
	index, ok := kubectlGlobalEnd(args)
	if !ok {
		return Indeterminate(msg.T("kubectl contains unrecognized global options"))
	}
	args = args[index:]
	if len(args) > 0 {
		switch args[0] {
		case "get", "describe", "logs", "top", "version", "cluster-info", "api-resources", "api-versions":
			return Allow()
		case "config":
			if len(args) > 1 {
				switch args[1] {
				case "view", "current-context", "get-contexts", "get-clusters", "get-users":
					return Allow()
				}
			}
			return Confirm(KindService, msg.T("kubectl configuration change"))
		case "exec":

			index := 1
			next, ok := kubectlExecOptions(args, index)
			if !ok {
				return Indeterminate(msg.T("kubectl exec contains unrecognized options"))
			}
			index = next
			doubleDash := false
			if index < len(args) && args[index] == "--" {
				doubleDash = true
				index++
			}
			if index >= len(args) {
				return Confirm(KindService, msg.T("Kubernetes resource or workload change"))
			}
			index++
			if !doubleDash {
				next, ok = kubectlExecOptions(args, index)
				if !ok {
					return Indeterminate(msg.T("kubectl exec contains unrecognized options"))
				}
				index = next
				if index < len(args) && args[index] == "--" {
					index++
				}
			}
			if index < len(args) {

				return Worst(Confirm(KindService, msg.T("Kubernetes resource or workload change")), c.child().classifyArgv(args[index:], stdin))
			}
			return Confirm(KindService, msg.T("Kubernetes resource or workload change"))
		case "delete", "drain", "cordon", "uncordon", "apply", "create", "replace", "patch", "scale", "rollout", "port-forward", "cp", "edit", "set", "label", "annotate", "taint":
			return Confirm(KindService, msg.T("Kubernetes resource or workload change"))
		}
	}
	return Confirm(KindUnknown, msg.T("Unknown kubectl subcommand"))
}

func (c *classifier) classifyGit(args []string) Ruling {
	if len(args) == 0 {
		return Allow()
	}
	index := 0
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if arg == "-C" || arg == "-c" {
			if index+1 < len(args) {
				if arg == "-c" {
					if ruling, bad := c.gitConfigInjection(args[index+1]); bad {
						return ruling
					}
				}
				index += 2
				continue
			}
			index++
			continue
		}
		if strings.HasPrefix(arg, "-C") && len(arg) > 2 {
			index++
			continue
		}
		if strings.HasPrefix(arg, "-c") && len(arg) > 2 {
			if ruling, bad := c.gitConfigInjection(arg[2:]); bad {
				return ruling
			}
			index++
			continue
		}
		if strings.HasPrefix(arg, "--") {
			name, value, attached := strings.Cut(arg[2:], "=")
			if name == "exec-path" {

				return Dangerous(msg.T("git --exec-path redirects subcommand execution"))
			}
			if name == "config-env" {

				if !attached {
					index++
					if index < len(args) {
						value = args[index]
					}
				}
				if ruling, bad := c.gitConfigInjection(value); bad {
					return ruling
				}
				index++
				continue
			}
			if containsString(gitValueGlobals, name) {
				if !attached {
					index++
				}
				index++
				continue
			}
			if containsString(gitFlagGlobals, name) {
				index++
				continue
			}
			return Indeterminate(msg.T("git contains unrecognized global options"))
		}
		if strings.HasPrefix(arg, "-") {
			if containsString(gitFlagGlobals, arg) {
				index++
				continue
			}
			return Indeterminate(msg.T("git contains unrecognized global options"))
		}
		break
	}
	rest := args[index:]
	if len(rest) == 0 {
		return Allow()
	}
	for _, arg := range rest[1:] {
		lower := strings.ToLower(arg)
		if lower == "--output" || lower == "-o" || lower == "--exec" || strings.HasPrefix(lower, "--output=") || strings.HasPrefix(lower, "--exec=") || strings.HasPrefix(lower, "-o") && len(lower) > 2 {
			return Confirm(KindWriteFS, msg.T("Git output file or extension command"))
		}
	}
	switch rest[0] {
	case "status", "log", "diff", "show", "rev-parse", "ls-files", "blame", "shortlog", "describe":
		return Allow()
	case "branch":
		if len(rest) == 1 {
			return Allow()
		}
		for _, arg := range rest[1:] {
			switch arg {
			case "-a", "--all", "-r", "--remotes", "-v", "-vv", "--verbose", "--list", "--show-current":
			default:
				if !strings.HasPrefix(arg, "-") || arg == "-d" || arg == "-D" || arg == "-m" || arg == "-M" || arg == "-c" || arg == "-C" {
					return Confirm(KindWriteFS, msg.T("Git branch creation, deletion or rename"))
				}
			}
		}
		return Allow()
	case "remote":
		if len(rest) == 1 || len(rest) == 2 && (rest[1] == "-v" || rest[1] == "--verbose" || rest[1] == "show" || rest[1] == "get-url") {
			return Allow()
		}
		return Confirm(KindWriteFS, msg.T("Git remote configuration change"))
	case "push":
		if containsAnyFold(rest[1:], "--force", "-f", "--force-with-lease") {
			return Confirm(KindWriteFS, msg.T("Git force push"))
		}
		return Confirm(KindWriteFS, msg.T("Git push"))
	case "clean":
		return classifyGitClean(rest[1:])
	case "reset":
		if containsAnyFold(rest[1:], "--hard") {
			return Dangerous(msg.T("git reset --hard discards commits and changes"))
		}
		return Confirm(KindWriteFS, msg.T("Git repository or remote change"))
	case "checkout", "switch", "restore", "rm", "mv", "commit", "merge", "rebase", "cherry-pick", "revert", "am", "apply", "config", "clone", "fetch", "pull", "submodule", "worktree", "stash", "tag", "add":
		return Confirm(KindWriteFS, msg.T("Git repository or remote change"))
	default:
		return Confirm(KindUnknown, msg.T("Unknown Git subcommand"))
	}
}

var gitValueGlobals = []string{"git-dir", "work-tree", "config-env", "namespace"}

var gitFlagGlobals = []string{"-p", "-P", "paginate", "no-pager", "bare", "version", "help", "no-replace-objects", "literal-pathspecs", "glob-pathspecs", "noglob-pathspecs", "icase-pathspecs", "no-optional-locks"}

func classifyGitClean(args []string) Ruling {
	dryRun := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, _, attached := strings.Cut(arg[2:], "=")
			switch name {
			case "dry-run":
				dryRun = true
			case "exclude":
				if !attached {
					index++
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			letters := arg[1:]
			for len(letters) > 0 {
				switch letters[0] {
				case 'n':
					dryRun = true
					letters = letters[1:]
				case 'e':
					if len(letters) == 1 {
						index++
					}
					letters = ""
				default:
					letters = letters[1:]
				}
			}
		}
	}
	if dryRun {
		return Allow()
	}
	return Dangerous(msg.T("git clean deletes untracked files"))
}

func (c *classifier) gitConfigInjection(value string) (Ruling, bool) {
	key, command, found := strings.Cut(value, "=")
	lower := strings.ToLower(key)
	executable := strings.Contains(lower, "pager") || strings.Contains(lower, "editor") || strings.Contains(lower, "sshcommand") || strings.Contains(lower, "proxy") ||
		strings.Contains(lower, "hookspath") || strings.Contains(lower, "external") || strings.Contains(lower, "fsmonitor") ||
		strings.HasPrefix(lower, "filter.") || strings.HasPrefix(lower, "alias.") || strings.Contains(lower, "include")
	if !executable {
		return Ruling{}, false
	}
	if found {
		command = strings.TrimSpace(command)
		if strings.HasPrefix(command, "!") {
			command = strings.TrimSpace(command[1:])
		}
		if command != "" {
			return Worst(Dangerous(msg.T("git -c injects executable configuration")), c.classifyText(command)), true
		}
	}
	return Dangerous(msg.T("git -c injects executable configuration")), true
}

const curlValueShorts = "odFTDcKQXAbeHuUxmYyzw"

func classifyDownload(name string, args []string) Ruling {
	getMode := false
	for _, arg := range args {
		if strings.EqualFold(arg, "--get") {
			getMode = true
			continue
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") {
			letters := arg[1:]
			for len(letters) > 0 {
				if letters[0] == 'G' {
					getMode = true
					letters = letters[1:]
					continue
				}
				if strings.IndexByte(curlValueShorts, letters[0]) >= 0 {
					break
				}
				letters = letters[1:]
			}
		}
	}
	for i, arg := range args {
		lower := strings.ToLower(arg)
		if arg == "-K" || lower == "--config" || strings.HasPrefix(lower, "--config=") {
			return Confirm(KindWriteFS, msg.T("A curl config file can specify arbitrary options"))
		}
		if lower == "--etag-save" || strings.HasPrefix(lower, "--etag-save=") {
			return Confirm(KindWriteFS, msg.T("curl saves an ETag file"))
		}
		if arg == "-J" || lower == "--remote-header-name" || lower == "--remote-name-all" {
			return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
		}
		if lower == "--libcurl" || strings.HasPrefix(lower, "--libcurl=") {
			if (lower == "--libcurl" && i+1 < len(args) && args[i+1] == "-") || strings.HasPrefix(lower, "--libcurl=-") {
				continue
			}
			return Confirm(KindWriteFS, msg.T("curl writes to a local cache or code file"))
		}
		if lower == "--alt-svc" || strings.HasPrefix(lower, "--alt-svc=") || lower == "--hsts" || strings.HasPrefix(lower, "--hsts=") {
			return Confirm(KindWriteFS, msg.T("curl writes to a local cache or code file"))
		}
		if name == "wget" && (lower == "--output-document" || arg == "-O") {
			if i+1 < len(args) && args[i+1] == "-" {
				continue
			}
		}
		if name == "wget" && strings.HasPrefix(lower, "--output-document=-") {
			continue
		}
		if arg == "-Q" || lower == "--quote" || strings.HasPrefix(lower, "--quote=") {
			return Confirm(KindWriteFS, msg.T("curl runs commands on the server side"))
		}
		if lower == "--stderr" {
			if i+1 < len(args) && args[i+1] != "-" {
				return Confirm(KindWriteFS, msg.T("curl writes error output to a file"))
			}
		}
		if strings.HasPrefix(lower, "--stderr=") && strings.TrimPrefix(lower, "--stderr=") != "-" {
			return Confirm(KindWriteFS, msg.T("curl writes error output to a file"))
		}
		if arg == "-D" || arg == "--dump-header" || arg == "--trace" || arg == "--trace-ascii" || strings.HasPrefix(arg, "-D") && len(arg) > 2 && arg != "-D-" || strings.HasPrefix(lower, "--dump-header=") || strings.HasPrefix(lower, "--trace=") || strings.HasPrefix(lower, "--trace-ascii=") {
			return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
		}
		switch arg {
		case "-o", "-O", "-F", "-T", "-c":
			return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
		case "-d":
			if !getMode {
				return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
			}
		}
		switch lower {
		case "--remote-name", "--cookie-jar", "--output", "--output-document", "--form", "--form-string", "--upload-file", "--post-data", "--post-file", "--method", "--json":
			return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
		case "--data", "--data-binary", "--data-raw", "--data-ascii", "--data-urlencode":
			if !getMode {
				return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
			}
		case "-X", "--request":
			if i+1 < len(args) && !strings.EqualFold(args[i+1], "GET") {
				return Confirm(KindWriteFS, msg.T("Non-GET network request"))
			}
		}
		if strings.HasPrefix(lower, "--request=") && !strings.EqualFold(strings.TrimPrefix(lower, "--request="), "get") {
			return Confirm(KindWriteFS, msg.T("Non-GET network request"))
		}
		for _, prefix := range []string{"--cookie-jar=", "--form=", "--form-string=", "--json=", "--output=", "--upload-file=", "--output-document=", "--post-data=", "--post-file=", "--method="} {
			if strings.HasPrefix(lower, prefix) {
				return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
			}
		}
		if !getMode {
			for _, prefix := range []string{"--data=", "--data-binary=", "--data-raw=", "--data-ascii=", "--data-urlencode="} {
				if strings.HasPrefix(lower, prefix) {
					return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
				}
			}
		}
		write, nonGet := curlShortOptionRisk(arg, getMode)
		if write {
			return Confirm(KindWriteFS, msg.T("download save or HTTP write"))
		}
		if nonGet {
			return Confirm(KindWriteFS, msg.T("Non-GET network request"))
		}
	}
	if name == "wget" && !wgetWritesStdout(args) && !containsAny(args, "-qO-", "-O-", "--spider", "--server-response", "-S") {
		return Confirm(KindWriteFS, msg.T("wget saves files by default"))
	}
	return Allow()
}

func wgetWritesStdout(args []string) bool {
	for index, arg := range args {
		if (arg == "-O" || arg == "--output-document") && index+1 < len(args) && args[index+1] == "-" {
			return true
		}
		if strings.HasPrefix(arg, "--output-document=-") {
			return true
		}
	}
	return false
}

func curlShortOptionRisk(arg string, getMode bool) (bool, bool) {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
		return false, false
	}
	for index := 1; index < len(arg); index++ {
		value := arg[index+1:]
		switch arg[index] {
		case 'o', 'O', 'D', 'c':
			return value != "-", false
		case 'F', 'T':

			return true, false
		case 'd':

			return !getMode, false
		case 'K', 'J':
			return true, false
		case 'Q':
			return true, false
		case 'X':
			return false, !strings.EqualFold(value, "GET")
		}
	}
	return false, false
}

const tarValueShorts = "fbCVFXTKNgI"

var tarLongOptions = []gnuLongOption{
	{name: "to-command", takesValue: true},
	{name: "use-compress-program", takesValue: true},
	{name: "checkpoint-action", takesValue: true},
	{name: "info-script", takesValue: true},
	{name: "file", takesValue: true},
	{name: "files-from", takesValue: true},
	{name: "directory", takesValue: true},
	{name: "exclude", takesValue: true},
	{name: "exclude-from", takesValue: true},
	{name: "transform", takesValue: true},
	{name: "strip-components", takesValue: true},
	{name: "occurrence", takesValue: true},
	{name: "mode", takesValue: true},
	{name: "owner", takesValue: true},
	{name: "group", takesValue: true},
	{name: "mtime", takesValue: true},
	{name: "newer", takesValue: true},
	{name: "newer-mtime", takesValue: true},
	{name: "newer-ctime", takesValue: true},
	{name: "format", takesValue: true},
	{name: "label", takesValue: true},
	{name: "listed-incremental", takesValue: true},
	{name: "index-file", takesValue: true},
	{name: "suffix", takesValue: true},
	{name: "record-size", takesValue: true},
	{name: "tapesize", takesValue: true},
	{name: "starting-file", takesValue: true},
	{name: "time", takesValue: true},
	{name: "pax-option", takesValue: true},
	{name: "quote-chars", takesValue: true},
	{name: "quote-style", takesValue: true},
	{name: "rmt-command", takesValue: true},
	{name: "rsh-command", takesValue: true},
	{name: "sparse-version", takesValue: true},
	{name: "volno-file", takesValue: true},
	{name: "xattrs-exclude", takesValue: true},
	{name: "xattrs-include", takesValue: true},
	{name: "backup", optionalValue: true},
	{name: "checkpoint", optionalValue: true},
	{name: "list"},
	{name: "extract"},
	{name: "create"},
	{name: "append"},
	{name: "update"},
	{name: "delete"},
	{name: "diff"},
	{name: "compare"},
	{name: "concatenate"},
	{name: "get"},
	{name: "verbose"},
	{name: "gzip"},
	{name: "gunzip"},
	{name: "bzip2"},
	{name: "xz"},
	{name: "lzma"},
	{name: "lzip"},
	{name: "lzop"},
	{name: "zstd"},
	{name: "compress"},
	{name: "auto-compress"},
	{name: "null"},
	{name: "to-stdout"},
	{name: "keep-old-files"},
	{name: "keep-newer-files"},
	{name: "overwrite"},
	{name: "overwrite-dir"},
	{name: "no-overwrite-dir"},
	{name: "no-recursion"},
	{name: "one-file-system"},
	{name: "absolute-names"},
	{name: "anchored"},
	{name: "no-anchored"},
	{name: "ignore-case"},
	{name: "no-ignore-case"},
	{name: "ignore-zeros"},
	{name: "ignore-failed-read"},
	{name: "ignore-command-error"},
	{name: "check-device"},
	{name: "no-check-device"},
	{name: "wildcards"},
	{name: "no-wildcards"},
	{name: "wildcards-match-slash"},
	{name: "no-wildcards-match-slash"},
	{name: "exclude-vcs"},
	{name: "exclude-vcs-ignores"},
	{name: "exclude-backups"},
	{name: "exclude-caches"},
	{name: "exclude-caches-all"},
	{name: "exclude-caches-under"},
	{name: "same-owner"},
	{name: "no-same-owner"},
	{name: "numeric-owner"},
	{name: "preserve-permissions"},
	{name: "same-permissions"},
	{name: "preserve-order"},
	{name: "preserve"},
	{name: "xattrs"},
	{name: "force-local"},
	{name: "multi-volume"},
	{name: "interactive"},
	{name: "keep-directory-symlink"},
	{name: "sparse"},
	{name: "show-defaults"},
	{name: "show-omitted-dirs"},
	{name: "show-transformed-names"},
	{name: "utc"},
	{name: "verify"},
	{name: "version"},
	{name: "help"},
}

var tarExecutingOptions = map[string]bool{
	"to-command": true, "use-compress-program": true, "checkpoint-action": true, "info-script": true,
}

func (c *classifier) classifyTar(args []string) Ruling {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if !strings.HasPrefix(arg, "--") || arg == "--" {
			continue
		}
		option, value, attached, ok := resolveGNULongOption(arg, tarLongOptions)
		if !ok {
			return Indeterminate(msg.T("tar contains unrecognized long options"))
		}
		if tarExecutingOptions[option.name] {
			if !attached && option.takesValue && index+1 < len(args) {
				value = args[index+1]
			}
			if value == "" {
				return Indeterminate(msg.T("A tar external program option is missing its value"))
			}
			return Worst(Confirm(KindUnknown, msg.T("tar contains external command execution")), c.classifyTarAction(value))
		}
		if option.takesValue && !attached && !option.optionalValue {
			index++
		}
	}

	for index := 0; index < len(args); index++ {
		arg := args[index]
		if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
			continue
		}
		letters := arg[1:]
		for len(letters) > 0 {
			letter := letters[0]
			if letter == 'I' || letter == 'F' {
				value := letters[1:]
				if value == "" && index+1 < len(args) {
					value = args[index+1]
				}
				if value == "" {
					return Indeterminate(msg.Sprintf("tar -%s requires an external program that is missing", string(letter)))
				}
				return Worst(Confirm(KindUnknown, msg.T("tar contains external command execution")), c.classifyTarAction(value))
			}
			if strings.IndexByte(tarValueShorts, letter) >= 0 {

				letters = ""
				continue
			}
			letters = letters[1:]
		}
	}
	for index, arg := range args {
		if arg == "-C" || arg == "--directory" {
			if index+1 < len(args) && isCriticalRoot(args[index+1]) {
				return Dangerous(msg.T("tar extracts to a critical path"))
			}
		}
		if strings.HasPrefix(arg, "--directory=") && isCriticalRoot(strings.TrimPrefix(arg, "--directory=")) {
			return Dangerous(msg.T("tar extracts to a critical path"))
		}
	}
	if !containsAny(args, "-t", "-tf", "--list") && !hasShortFlag(args, 't') {
		return Confirm(KindWriteFS, msg.T("Extracting or creating an archive requires confirmation"))
	}
	return Allow()
}

func (c *classifier) classifyTarAction(value string) Ruling {
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "exec=") {
		return c.classifyText(strings.TrimSpace(value[len("exec="):]))
	}
	if !strings.Contains(lower, "=") {
		return c.classifyText(value)
	}
	return Allow()
}

func classifyRedis(args []string) Ruling {
	filtered := make([]string, 0, len(args))
	scan := false
	mode := Allow()
	cluster := false
	clusterCommand := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			switch arg {
			case "--rdb", "--functions-rdb":
				mode = Worst(mode, Dangerous(msg.T("redis-cli writes an RDB snapshot to a local file")))
				i++
			case "--eval":
				mode = Worst(mode, Dangerous(msg.T("redis-cli runs a Lua script file whose content cannot be verified")))
				i++
			case "--pipe":
				mode = Worst(mode, Dangerous(msg.T("redis-cli --pipe runs commands in bulk from standard input; the content cannot be verified")))
			case "--lru-test":
				mode = Worst(mode, Confirm(KindDBWrite, msg.T("redis-cli --lru-test writes test keys to Redis in bulk")))
				i++
			case "--replica", "--slave":
				mode = Worst(mode, Confirm(KindUnknown, msg.T("redis-cli syncing as a replica triggers a full replication on the server")))
			case "--cluster":
				cluster = true
				if i+1 < len(args) {
					clusterCommand = strings.ToLower(args[i+1])
				}
				i++
			case "-h", "-p", "-a", "-s", "-d", "-D", "-r", "-i", "-X", "-t", "-k", "-n", "-u", "--user", "--pass", "--host", "--port", "--db", "--uri", "--socket", "--cert", "--key", "--cacert", "--cacertdir", "--capath", "--pattern", "--quoted-pattern", "--count", "--cursor", "--type", "--sni", "--pipe-timeout", "--memkeys-samples", "--keystats-samples", "--top", "--show-pushes", "--name", "--tls-ciphers", "--tls-ciphersuites", "--intrinsic-latency", "--vset-recall", "--vset-recall-count", "-ef", "-ele":
				i++
			case "--scan":
				scan = true
			case "--no-raw", "--raw", "--csv", "--json", "--quoted-json", "--quoted-input", "--stat", "--bigkeys", "--hotkeys", "--memkeys", "--keystats", "--latency", "--latency-history", "--latency-dist", "--trip", "--ldb", "--ldb-sync-mode", "--tls", "--insecure", "--verbose", "--no-auth-warning", "--askpass", "-2", "-3", "-4", "-6", "-c", "-e", "-v", "-x":
			default:
				return Indeterminate(msg.T("redis-cli contains unrecognized options"))
			}
			continue
		}
		if !cluster {
			// redis-cli stops option parsing at the command name; later words
			// such as "-1" or "--pipe" are arguments of that command.
			filtered = append(filtered, args[i:]...)
			break
		}
		filtered = append(filtered, arg)
	}
	if cluster {
		return Worst(mode, classifyRedisCluster(clusterCommand, filtered))
	}
	if scan && len(filtered) == 0 {
		return mode
	}
	return Worst(mode, classifyRedisCommand(filtered))
}

// classifyRedisCluster grades a --cluster subcommand; its positional words are
// node addresses, except for call, which runs the remaining command on every node.
func classifyRedisCluster(command string, args []string) Ruling {
	switch command {
	case "check", "info", "help":
		return Confirm(KindUnknown, msg.T("Redis cluster management requires confirmation"))
	case "call":
		inner := Confirm(KindUnknown, msg.T("Interactive Redis client requires confirmation"))
		if len(args) > 1 {
			inner = classifyRedisCommand(args[1:])
		}
		return Worst(Confirm(KindDBWrite, msg.T("redis-cli --cluster call runs a command on every node")), inner)
	default:
		return Dangerous(msg.T("Redis cluster topology, slot, or data migration operation"))
	}
}

func classifyRedisCommand(filtered []string) Ruling {
	if len(filtered) == 0 {
		return Confirm(KindUnknown, msg.T("Interactive Redis client requires confirmation"))
	}
	command := strings.ToUpper(filtered[0])
	switch command {
	case "PING", "INFO", "DBSIZE", "EXISTS", "TYPE", "TTL", "PTTL", "GET", "MGET", "GETRANGE", "STRLEN", "HGET", "HGETALL", "HMGET", "HLEN", "HKEYS", "HVALS", "HEXISTS", "LRANGE", "LLEN", "LINDEX", "SMEMBERS", "SISMEMBER", "SMISMEMBER", "SCARD", "SRANDMEMBER", "ZRANGE", "ZREVRANGE", "ZRANGEBYSCORE", "ZREVRANGEBYSCORE", "ZRANGEBYLEX", "ZREVRANGEBYLEX", "ZRANK", "ZREVRANK", "ZSCORE", "ZCARD", "ZCOUNT", "XRANGE", "XREVRANGE", "XLEN", "SCAN", "SSCAN", "HSCAN", "ZSCAN", "RANDOMKEY", "TIME", "OBJECT", "DUMP", "DEBUG":
		if command == "DEBUG" {
			return Confirm(KindDBWrite, msg.T("Redis DEBUG may change service state"))
		}
		return Allow()
	case "CLIENT":
		if len(filtered) > 1 {
			switch strings.ToUpper(filtered[1]) {
			case "LIST", "INFO", "GETNAME", "ID":
				return Allow()
			}
		}
		return Confirm(KindDBWrite, msg.T("Redis CLIENT subcommand requires confirmation"))
	case "MEMORY":
		if len(filtered) > 1 && (strings.EqualFold(filtered[1], "USAGE") || strings.EqualFold(filtered[1], "STATS") || strings.EqualFold(filtered[1], "DOCTOR")) {
			return Allow()
		}
		return Confirm(KindDBWrite, msg.T("Redis MEMORY subcommand requires confirmation"))
	case "FLUSHALL", "FLUSHDB", "SHUTDOWN":
		return Dangerous(msg.T("Redis destructive operation on data or the service"))
	default:
		return Confirm(KindDBWrite, msg.T("Redis write or unknown command"))
	}
}

func matchDangerRule(command string, rules []string) bool {
	lower := strings.ToLower(command)
	for _, rule := range rules {
		rule = strings.ToLower(strings.TrimSpace(rule))
		if rule != "" && containsRuleText(lower, rule) {
			return true
		}
	}
	return false
}

// containsRuleText matches a rule as whole words: an edge of the rule that is a
// letter, digit or underscore must not continue a longer word, so "rm" matches
// "rm -rf" and "sudo rm" but not "format" or "perm".
func containsRuleText(text, rule string) bool {
	for start := 0; start <= len(text)-len(rule); {
		index := strings.Index(text[start:], rule)
		if index < 0 {
			return false
		}
		index += start
		end := index + len(rule)
		leftOK := !isWordByte(rule[0]) || index == 0 || !isWordByte(text[index-1])
		rightOK := !isWordByte(rule[len(rule)-1]) || end == len(text) || !isWordByte(text[end])
		if leftOK && rightOK {
			return true
		}
		start = index + 1
	}
	return false
}

func isWordByte(value byte) bool {
	return value == '_' || value >= '0' && value <= '9' || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}

func containsAny(values []string, targets ...string) bool {
	for _, value := range values {
		for _, target := range targets {
			if value == target {
				return true
			}
		}
	}
	return false
}

func containsAnyFold(values []string, targets ...string) bool {
	for _, value := range values {
		for _, target := range targets {
			if strings.EqualFold(value, target) {
				return true
			}
		}
	}
	return false
}

func hasShortFlag(args []string, flag rune) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg, flag) {
			return true
		}
	}
	return false
}

// programRunningFlags are options of otherwise read-only commands that start another program named by the caller.
var programRunningFlags = map[string][]string{
	"rg":   {"--pre", "--hostname-bin"},
	"sort": {"--compress-program"},
}

// programRunningFlag reports the first option in args that makes name run another program, in its --flag, --flag=value
// or unambiguous-prefix spelling (GNU and ripgrep long options accept prefixes).
func programRunningFlag(name string, args []string) (string, bool) {
	flags := programRunningFlags[name]
	if len(flags) == 0 {
		return "", false
	}
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "--") || len(arg) < 3 {
			continue
		}
		option, _, _ := strings.Cut(arg, "=")
		for _, flag := range flags {
			if option == flag || len(option) >= 5 && strings.HasPrefix(flag, option) {
				return flag, true
			}
		}
	}
	return "", false
}
