package worktree

import (
	"os"
	"regexp"
	"strings"
)

// Dotenv is a .env file edited in place: Set changes a key's line and keeps every other line,
// comment and blank line as it was.
type Dotenv struct {
	lines []string
}

// ReadDotenv reads the .env file at path.
func ReadDotenv(path string) (*Dotenv, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	return &Dotenv{lines: strings.Split(strings.TrimSuffix(text, "\n"), "\n")}, nil
}

// Write saves the file to path.
func (d *Dotenv) Write(path string) error {
	return os.WriteFile(path, []byte(strings.Join(d.lines, "\n")+"\n"), 0o644)
}

// line finds the last assignment of key, the one dotenv parsers use: its index, and the value
// as written (quotes included).
func (d *Dotenv) line(key string) (int, string) {
	return d.lineBefore(key, len(d.lines))
}

// lineBefore is line, among the lines before line end.
func (d *Dotenv) lineBefore(key string, end int) (int, string) {
	for i := end - 1; i >= 0; i-- {
		l := strings.TrimSpace(d.lines[i])
		l = strings.TrimPrefix(l, "export ")
		name, value, ok := strings.Cut(l, "=")
		if ok && strings.TrimSpace(name) == key {
			return i, strings.TrimSpace(value)
		}
	}
	return -1, ""
}

// Has reports whether key is assigned.
func (d *Dotenv) Has(key string) bool {
	i, _ := d.line(key)
	return i >= 0
}

// Get returns key's value without its quotes ("" when it isn't assigned). An unquoted value
// ends at a comment.
func (d *Dotenv) Get(key string) string {
	_, raw := d.line(key)
	return unquote(raw)
}

// reference is a variable a value refers to, as phpdotenv reads them.
var reference = regexp.MustCompile(`\$\{([a-zA-Z0-9_.]+)\}`)

// Resolve is Get with the ${NAME} references resolved as Laravel's phpdotenv does: in unquoted
// and double-quoted values, NAME is taken from env, else from an assignment on an earlier line
// (resolved likewise), else the reference stays as written. Single-quoted values are literal.
func (d *Dotenv) Resolve(key string, env func(string) (string, bool)) string {
	i, raw := d.line(key)
	return d.resolve(i, raw, env)
}

func (d *Dotenv) resolve(i int, raw string, env func(string) (string, bool)) string {
	value := unquote(raw)
	if i < 0 || strings.HasPrefix(raw, "'") {
		return value
	}
	return reference.ReplaceAllStringFunc(value, func(ref string) string {
		name := reference.FindStringSubmatch(ref)[1]
		if v, ok := env(name); ok {
			return v
		}
		if j, earlier := d.lineBefore(name, i); j >= 0 {
			return d.resolve(j, earlier, env)
		}
		return ref
	})
}

// unquote is a value as written without its quotes. An unquoted value ends at a comment, which
// starts at a # even without a space before it, as in phpdotenv.
func unquote(raw string) string {
	if len(raw) >= 2 && (raw[0] == '"' || raw[0] == '\'') {
		if end := strings.IndexByte(raw[1:], raw[0]); end >= 0 {
			value := raw[1 : end+1]
			if raw[0] == '"' {
				value = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(value)
			}
			return value
		}
	}
	if i := strings.IndexByte(raw, '#'); i >= 0 {
		raw = raw[:i]
	}
	return strings.TrimSpace(raw)
}

// Set assigns key: its last line is replaced, keeping double quotes when it had them, or a new
// line is added at the end. A value with a backslash (a Windows path) that needs quotes gets
// single quotes, in which dotenv parsers take it as written.
func (d *Dotenv) Set(key, value string) {
	i, raw := d.line(key)
	switch {
	case !strings.HasPrefix(raw, `"`) && !strings.ContainsAny(value, " #\"'") && value == strings.TrimSpace(value):
	case strings.Contains(value, `\`) && !strings.Contains(value, "'"):
		value = "'" + value + "'"
	default:
		value = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
	}
	if i < 0 {
		d.lines = append(d.lines, key+"="+value)
		return
	}
	prefix := ""
	if strings.HasPrefix(strings.TrimSpace(d.lines[i]), "export ") {
		prefix = "export "
	}
	d.lines[i] = prefix + key + "=" + value
}
