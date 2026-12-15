package guard

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strconv"
	"strings"
	"unicode"
)

type sqlToken struct {
	text    string
	keyword bool
	quoted  bool
	literal string
}

func ClassifySQL(statement string, rules []string) Ruling {
	result := Allow()
	if matchDangerRule(statement, rules) {
		result = CustomRuleHit(msg.T("Matches a custom dangerous rule"))
	}
	statements, err := splitSQL(statement)
	if err != nil {
		return Worst(result, Indeterminate(msg.T("SQL quotes or comments are not closed, so it cannot be analyzed safely")))
	}
	for _, tokens := range statements {
		if len(tokens) == 0 {
			continue
		}
		result = Worst(result, classifySQLStatement(tokens))
		if result.Risk == Forbidden {
			return result
		}
	}
	if len(statements) == 0 {
		return Worst(result, Confirm(KindDBWrite, msg.T("Empty SQL or no valid statements")))
	}
	if result.Risk == Safe && strings.TrimSpace(statement) != "" {
		return result
	}
	return result
}

func classifySQLStatement(tokens []sqlToken) Ruling {
	first := strings.ToUpper(tokens[0].text)
	switch first {
	case "SELECT", "SHOW", "DESC", "DESCRIBE", "VALUES", "TABLE":
		return classifyReadSQL(tokens)
	case "WITH":
		return classifyReadSQL(tokens)
	case "EXPLAIN":
		for i, token := range tokens {
			if token.keyword && token.text == "ANALYZE" {
				if i+1 < len(tokens) {
					return classifySQLStatement(tokens[i+1:])
				}
				return Confirm(KindDBWrite, msg.T("EXPLAIN ANALYZE target is unclear"))
			}
		}
		if len(tokens) > 1 {
			next := strings.ToUpper(tokens[1].text)
			if next != "SELECT" && next != "WITH" && next != "SHOW" && next != "DESC" && next != "DESCRIBE" {
				return Confirm(KindDBWrite, msg.T("EXPLAIN with a non-read-only statement requires confirmation"))
			}
		}
		return classifyReadSQL(tokens)
	case "DROP":
		if hasKeywordSequence(tokens, "DATABASE") || hasKeywordSequence(tokens, "SCHEMA") {
			return Deny(msg.T("DROP DATABASE / DROP SCHEMA is not allowed"))
		}
		return Dangerous(msg.T("DROP deletes database objects"))
	case "TRUNCATE":
		return Dangerous(msg.T("TRUNCATE empties tables"))
	case "DELETE":
		return Dangerous(msg.T("DELETE deletes data"))
	case "COPY":
		if hasKeywordSequence(tokens, "PROGRAM") {
			return Dangerous(msg.T("COPY PROGRAM runs system commands"))
		}
		return Confirm(KindDBWrite, msg.T("COPY reads and writes the database or files"))
	case "INSERT", "UPDATE", "REPLACE", "MERGE", "CREATE", "ALTER", "RENAME", "GRANT", "REVOKE", "SET", "USE", "CALL", "DO", "LOAD", "IMPORT", "ATTACH", "DETACH", "VACUUM", "OPTIMIZE", "ANALYZE", "LOCK", "UNLOCK", "BEGIN", "START", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE":
		return Confirm(KindDBWrite, msg.T("SQL write, session or transaction control"))
	default:
		return Confirm(KindDBWrite, msg.T("Unknown SQL statement requires confirmation"))
	}
}

func classifyReadSQL(tokens []sqlToken) Ruling {
	if hasUnknownSQLFunction(tokens) {
		return Confirm(KindDBWrite, msg.T("Unknown SQL function may have write or lock side effects"))
	}
	for i, token := range tokens {
		if i+1 < len(tokens) && tokens[i+1].text == "(" {
			if _, ok := readOnlySQLFunctions[token.text]; ok {
				continue
			}
		}
		if !token.keyword {
			continue
		}
		switch token.text {
		case "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE", "CREATE", "ALTER", "DROP", "TRUNCATE", "GRANT", "REVOKE", "CALL", "LOAD", "SET", "USE":
			if i == 0 && (token.text == "SET" || token.text == "USE") {
				return Confirm(KindDBWrite, msg.T("SQL session state change"))
			}
			return Confirm(KindDBWrite, msg.T("The read-only prefix contains a write operation"))
		case "OUTFILE", "DUMPFILE":
			if i+1 < len(tokens) && isCriticalWriteTarget(tokens[i+1].literal) {
				return Dangerous(msg.T("SELECT writes to a critical system path"))
			}
			return Confirm(KindWriteFS, msg.T("SELECT writes to server files"))
		case "INTO":
			if i+1 < len(tokens) && tokens[i+1].keyword && (tokens[i+1].text == "OUTFILE" || tokens[i+1].text == "DUMPFILE") {
				if i+2 < len(tokens) && isCriticalWriteTarget(tokens[i+2].literal) {
					return Dangerous(msg.T("SELECT writes to a critical system path"))
				}
				return Confirm(KindWriteFS, msg.T("SELECT writes to server files"))
			}
			if startsWithKeyword(tokens[0], "SELECT") {
				return Confirm(KindDBWrite, msg.T("SELECT INTO creates or modifies tables"))
			}
		case "FOR":
			if i+1 < len(tokens) && tokens[i+1].keyword && tokens[i+1].text == "UPDATE" {
				return Confirm(KindDBWrite, msg.T("Row-locking queries require confirmation"))
			}
		case "LOCK":
			return Confirm(KindDBWrite, msg.T("Table-locking or row-locking queries require confirmation"))
		}
	}
	return Allow()
}

func startsWithKeyword(token sqlToken, keyword string) bool {
	return token.keyword && token.text == keyword
}

func hasKeywordSequence(tokens []sqlToken, keyword string) bool {
	for _, token := range tokens[1:] {
		if token.keyword && token.text == keyword {
			return true
		}
	}
	return false
}

func splitSQL(input string) ([][]sqlToken, error) {
	var result [][]sqlToken
	var current []sqlToken
	var word strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		value := word.String()
		upper := strings.ToUpper(value)
		current = append(current, sqlToken{text: upper, keyword: isSQLKeyword(upper)})
		word.Reset()
	}
	runes := []rune(input)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if unicode.IsSpace(r) {
			flush()
			continue
		}
		if r == '-' && i+2 < len(runes) && runes[i+1] == '-' && (unicode.IsSpace(runes[i+2]) || unicode.IsControl(runes[i+2])) {
			flush()
			i += 2
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			continue
		}
		if r == '#' {
			flush()
			for i+1 < len(runes) && runes[i+1] != '\n' {
				i++
			}
			continue
		}
		if r == '/' && i+1 < len(runes) && runes[i+1] == '*' {
			flush()
			executable := i+2 < len(runes) && runes[i+2] == '!'
			start := i + 2
			if executable {
				start++
			}
			end := -1
			quote := rune(0)
			escaped := false
			for i = start; i+1 < len(runes); i++ {
				current := runes[i]
				if escaped {
					escaped = false
					continue
				}
				if current == '\\' {
					escaped = true
					continue
				}
				if quote != 0 {
					if current == quote {
						quote = 0
					}
					continue
				}
				if current == '\'' || current == '"' || current == '`' {
					quote = current
					continue
				}
				if current == '*' && runes[i+1] == '/' {
					end = i
					break
				}
			}
			if end < 0 {
				return nil, strconv.ErrSyntax
			}
			if executable {
				nested, err := splitSQL(string(runes[start:end]))
				if err != nil {
					return nil, err
				}
				for _, tokens := range nested {
					if len(tokens) > 0 {
						version := true
						for _, r := range tokens[0].text {
							if r < '0' || r > '9' {
								version = false
								break
							}
						}
						if version {
							tokens = tokens[1:]
						}
					}
					current = append(current, tokens...)
				}
			}
			i = end + 1
			continue
		}
		if r == '\'' || r == '"' || r == '`' {
			flush()
			quote := r
			closed := false
			var quoted strings.Builder
			for i+1 < len(runes) {
				i++
				if runes[i] == '\\' && quote != '`' && i+1 < len(runes) {
					i++
					quoted.WriteRune(runes[i])
					continue
				}
				if runes[i] == quote {
					if i+1 < len(runes) && runes[i+1] == quote {
						i++
						quoted.WriteRune(quote)
						continue
					}
					closed = true
					break
				}
				quoted.WriteRune(runes[i])
			}
			if !closed {
				return nil, strconv.ErrSyntax
			}
			if quote == '`' || quote == '"' {
				current = append(current, sqlToken{text: strings.ToUpper(quoted.String()), quoted: true})
			} else {
				current = append(current, sqlToken{text: "<literal>", literal: quoted.String()})
			}
			continue
		}
		if r == '$' {
			flush()
			tagEnd := i + 1
			for tagEnd < len(runes) && (unicode.IsLetter(runes[tagEnd]) || unicode.IsDigit(runes[tagEnd]) || runes[tagEnd] == '_') {
				tagEnd++
			}
			if tagEnd < len(runes) && runes[tagEnd] == '$' {
				tag := string(runes[i : tagEnd+1])
				remainder := string(runes[tagEnd+1:])
				end := strings.Index(remainder, tag)
				if end < 0 {
					return nil, strconv.ErrSyntax
				}
				consumed := tagEnd + 1 + end + len(tag) - 1
				i = consumed
				current = append(current, sqlToken{text: "<literal>"})
				continue
			}
		}
		if r == ';' {
			flush()
			if len(current) != 0 {
				result = append(result, current)
				current = nil
			}
			continue
		}
		if strings.ContainsRune("(),.*=<>!+-/%", r) {
			flush()
			current = append(current, sqlToken{text: string(r)})
			continue
		}
		word.WriteRune(r)
	}
	flush()
	if len(current) != 0 {
		result = append(result, current)
	}
	return result, nil
}

func isSQLKeyword(value string) bool {
	_, ok := sqlKeywords[value]
	return ok
}

var sqlKeywords = func() map[string]struct{} {
	values := strings.Fields(`SELECT SHOW DESC DESCRIBE VALUES TABLE WITH EXPLAIN ANALYZE INSERT UPDATE DELETE REPLACE MERGE CREATE ALTER DROP TRUNCATE GRANT REVOKE SET USE CALL DO LOAD IMPORT ATTACH DETACH VACUUM OPTIMIZE LOCK UNLOCK BEGIN START COMMIT ROLLBACK SAVEPOINT RELEASE DATABASE SCHEMA OUTFILE DUMPFILE INTO FOR SHARE MODE RENAME AS FROM WHERE JOIN INNER LEFT RIGHT FULL OUTER CROSS ON GROUP ORDER BY HAVING LIMIT OFFSET UNION ALL DISTINCT CASE WHEN THEN ELSE END CAST COLLATE ASC NULL NOT AND OR IS IN BETWEEN LIKE OVER PARTITION WINDOW COPY PROGRAM`)
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}()
