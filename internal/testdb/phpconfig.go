package testdb

import (
	"regexp"
	"slices"
	"strings"
)

// phpCode is PHP source with its comments blanked out, strings kept as they are, so a search in it
// finds only code.
func phpCode(src string) string {
	out := []byte(src)
	for i := 0; i < len(out); i++ {
		switch c := out[i]; {
		case c == '\'' || c == '"':
			i = stringEnd(src, i)
		case c == '#' || (c == '/' && i+1 < len(out) && out[i+1] == '/'):
			for ; i < len(out) && out[i] != '\n'; i++ {
				out[i] = ' '
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			stop := len(out)
			if end >= 0 {
				stop = i + 2 + end + 2
			}
			for ; i < stop; i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
			i--
		}
	}
	return string(out)
}

// stringEnd is the index of the quote that ends the PHP string starting at start.
func stringEnd(src string, start int) int {
	quote := src[start]
	for i := start + 1; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case quote:
			return i
		}
	}
	return len(src)
}

// arrayEntry is the code of the array that key is set to in code ('key' => [...] or array(...)),
// after the position from; "" when there is none.
func arrayEntry(code string, from int, key string) string {
	re := regexp.MustCompile(`['"]` + regexp.QuoteMeta(key) + `['"]\s*=>\s*(\[|array\s*\()`)
	loc := re.FindStringIndex(code[from:])
	if loc == nil {
		return ""
	}
	start := from + loc[1] - 1
	depth := 0
	for i := start; i < len(code); i++ {
		switch code[i] {
		case '\'', '"':
			i = stringEnd(code, i)
		case '[', '(':
			depth++
		case ']', ')':
			depth--
			if depth == 0 {
				return code[start : i+1]
			}
		}
	}
	return ""
}

// A urlVar is a variable a 'url' value reads with env().
type urlVar struct {
	Key string
	// OrElse tells that an empty value falls through to the next variable, as in
	// env('A') ?: env('B'); with env('A', env('B')), A set but empty is the URL.
	OrElse bool
	// Next is the index of the variable tried after this one when it is set but empty and
	// OrElse: the first one past its call, its own defaults aside.
	Next int
}

// urlEnvKeys are the variables among keys that the 'url' values in code read with env(), in the
// order the calls appear: an outer call before the one in its default (env('A', env('B'))), which
// is the order Laravel tries them in. Text in strings, and other values, don't count.
func urlEnvKeys(code string, keys []string) []urlVar {
	var calls []envCall
	for i := 0; i < len(code); i++ {
		if code[i] != '\'' && code[i] != '"' {
			continue
		}
		end := stringEnd(code, i)
		literal := code[i+1 : min(end, len(code))]
		i = end
		if literal != "url" {
			continue
		}
		arrow := arrowAfter.FindStringIndex(code[min(end+1, len(code)):])
		if arrow == nil || arrow[0] != 0 {
			continue
		}
		valueStart := end + 1 + arrow[1]
		stop := valueEnd(code, valueStart)
		for _, call := range envCalls(code[:stop], valueStart) {
			// Every call counts, repeated ones too: env('A') ?: env('A', env('B')) stops at the
			// second A when A is set but empty.
			if slices.Contains(keys, call.key) {
				calls = append(calls, call)
			}
		}
		i = stop - 1
	}

	vars := make([]urlVar, len(calls))
	for i, call := range calls {
		next := len(calls)
		for j := i + 1; j < len(calls); j++ {
			if calls[j].start > call.end {
				next = j
				break
			}
		}
		// A default inside a call whose value falls through on empty falls through with it.
		orElse := slices.ContainsFunc(calls, func(c envCall) bool { return c.orElse && c.start <= call.start && call.end <= c.end })
		vars[i] = urlVar{Key: call.key, OrElse: orElse, Next: next}
	}
	return vars
}

var arrowAfter = regexp.MustCompile(`^\s*=>\s*`)

// valueEnd is where the array value starting at start ends: at the comma or closing bracket
// that ends its entry, strings and nested brackets aside.
func valueEnd(code string, start int) int {
	depth := 0
	for i := start; i < len(code); i++ {
		switch code[i] {
		case '\'', '"':
			i = stringEnd(code, i)
		case '[', '(':
			depth++
		case ']', ')':
			if depth == 0 {
				return i
			}
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return len(code)
}

// An envCall is an env() call: the variable it reads, where it starts and where its closing
// parenthesis is, and whether ?: follows it, so that an empty value falls through.
type envCall struct {
	key        string
	start, end int
	orElse     bool
}

// envCalls are the env() and \env() calls in code from from on, in order, outside strings, whose
// first argument is a plain string: env('DB_URL' . '_X') reads another variable.
func envCalls(code string, from int) []envCall {
	var calls []envCall
	for i := from; i < len(code); i++ {
		c := code[i]
		if c != '\'' && c != '"' {
			continue
		}
		end := stringEnd(code, i)
		literal := code[i+1 : min(end, len(code))]
		before := strings.TrimRight(code[:i], " \t\n\r")
		i = end
		after := strings.TrimLeft(code[min(end+1, len(code)):], " \t\n\r")
		if !strings.HasSuffix(before, "(") || after == "" || (after[0] != ',' && after[0] != ')') {
			continue
		}
		open := len(before) - 1
		name := strings.TrimRight(before[:open], " \t\n\r")
		if !strings.HasSuffix(name, "env") {
			continue
		}
		prefix := strings.TrimSuffix(strings.TrimSuffix(name, "env"), "\\") // \env() is the global env()
		if prefix != "" && isIdentChar(prefix[len(prefix)-1]) {
			continue
		}
		start := len(prefix)
		closing := closingParen(code, open)
		calls = append(calls, envCall{key: literal, start: start, end: closing, orElse: shortTernary(code[min(closing+1, len(code)):])})
	}
	return calls
}

// shortTernary tells that code, which follows a call, goes on with ?:, spaces between ? and :
// included, past the parentheses around the call: (env('A')) ? : env('B'). A full ternary,
// env('A') ? x : y, and ?? don't count.
func shortTernary(code string) bool {
	for {
		code = strings.TrimLeft(code, " \t\n\r")
		if !strings.HasPrefix(code, ")") {
			break
		}
		code = code[1:]
	}
	rest, ok := strings.CutPrefix(code, "?")
	return ok && strings.HasPrefix(strings.TrimLeft(rest, " \t\n\r"), ":")
}

// closingParen is where the parenthesis opened at open closes, strings and nested brackets
// aside; len(code) when it doesn't.
func closingParen(code string, open int) int {
	depth := 0
	for i := open; i < len(code); i++ {
		switch code[i] {
		case '\'', '"':
			i = stringEnd(code, i)
		case '[', '(':
			depth++
		case ']', ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(code)
}

func isIdentChar(c byte) bool {
	return c == '_' || c == '\\' || c == '$' || c == '>' || c == ':' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}
