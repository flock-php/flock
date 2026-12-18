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

// envCall is a call of env() in any spacing PHP takes; its first group is the variable.
var envCall = regexp.MustCompile(`\benv\s*\(\s*['"]([A-Za-z0-9_.]+)['"]\s*[,)]`)

// envKeys are the variables among keys that code reads with env(), in the order the calls
// appear: an outer call before the one in its default (env('A', env('B'))), which is the order
// Laravel tries them in.
func envKeys(code string, keys []string) []string {
	var found []string
	for _, m := range envCall.FindAllStringSubmatch(code, -1) {
		if slices.Contains(keys, m[1]) && !slices.Contains(found, m[1]) {
			found = append(found, m[1])
		}
	}
	return found
}
