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

// urlEnvKeys are the variables among keys that the 'url' values in code read with env(), in the
// order the calls appear: an outer call before the one in its default (env('A', env('B'))), which
// is the order Laravel tries them in. Text in strings, and other values, don't count.
func urlEnvKeys(code string, keys []string) []string {
	var found []string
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
		value := code[valueStart:valueEnd(code, valueStart)]
		for _, key := range envCalls(value) {
			if slices.Contains(keys, key) && !slices.Contains(found, key) {
				found = append(found, key)
			}
		}
		i = valueStart + len(value) - 1
	}
	return found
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

// envCalls are the variables the env() calls in code read, in order, outside strings.
func envCalls(code string) []string {
	var keys []string
	for i := 0; i < len(code); i++ {
		c := code[i]
		if c == '\'' || c == '"' {
			end := stringEnd(code, i)
			// The string is a variable when it is env()'s first argument.
			before := strings.TrimRight(code[:i], " \t\n\r")
			if strings.HasSuffix(before, "(") {
				name := strings.TrimRight(before[:len(before)-1], " \t\n\r")
				if strings.HasSuffix(name, "env") && (len(name) == 3 || !isIdentChar(name[len(name)-4])) {
					keys = append(keys, code[i+1:min(end, len(code))])
				}
			}
			i = end
		}
	}
	return keys
}

func isIdentChar(c byte) bool {
	return c == '_' || c == '\\' || c == '$' || c == '>' || c == ':' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}
