package config

import (
	"regexp"
	"strconv"
	"strings"
)

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)

// ParseEnvFile reads a .env file the way most .env tools do, matching the Java server's DotEnv reader. Each line is
// read on its own:
//
//   - blank lines and lines starting with "#" are skipped; an optional "export " prefix is allowed
//   - KEY=value: an unquoted value ends at a "#" that follows a space or tab, and is trimmed
//   - KEY="value": double quotes allow \", \\, \n and \t; KEY='value' is taken literally; only a comment may follow
//     the closing quote; the quotes aren't part of the value
//   - a line that can't be read is passed to logf as an error with its line number and, when known, its key (never
//     its value, which may be a secret) and skipped, so the rest of the file still applies
//
// name is the file name used in those messages.
func ParseEnvFile(source, name string, logf func(string)) map[string]string {
	if logf == nil {
		logf = func(string) {}
	}
	values := map[string]string{}
	for i, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 && strings.HasPrefix(line, "\uFEFF") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		lineNo := strconv.Itoa(i + 1)
		eq := strings.IndexByte(line, '=')
		key := ""
		if eq > 0 {
			key = strings.TrimSpace(line[:eq])
		}
		if eq <= 0 || !envKey.MatchString(key) {
			logf("CONFIG ERROR: " + name + " line " + lineNo + " isn't KEY=value. Skipping it.")
			continue
		}
		value, ok := readEnvValue(line[eq+1:])
		if !ok {
			logf("CONFIG ERROR: " + name + " line " + lineNo + " (" + key + ") has an unclosed quote or text after the closing quote. Skipping it.")
			continue
		}
		values[key] = value
	}
	return values
}

// readEnvValue returns the value of the text after "=", or false when it can't be read.
func readEnvValue(raw string) (string, bool) {
	rest := strings.TrimSpace(raw)
	if rest == "" {
		return "", true
	}
	if quote := rest[0]; quote == '"' || quote == '\'' {
		var out strings.Builder
		i, closed := 1, false
		for i < len(rest) {
			c := rest[i]
			if quote == '"' && c == '\\' && i+1 < len(rest) {
				switch next := rest[i+1]; next {
				case 'n':
					out.WriteByte('\n')
				case 't':
					out.WriteByte('\t')
				case '"':
					out.WriteByte('"')
				case '\\':
					out.WriteByte('\\')
				default:
					out.WriteByte(c)
					out.WriteByte(next)
				}
				i += 2
				continue
			}
			if c == quote {
				closed = true
				i++
				break
			}
			out.WriteByte(c)
			i++
		}
		if !closed {
			return "", false
		}
		if after := strings.TrimSpace(rest[i:]); after != "" && !strings.HasPrefix(after, "#") {
			return "", false
		}
		return out.String(), true
	}
	// Unquoted: a # after a space or tab starts a comment
	for i := 1; i < len(rest); i++ {
		if rest[i] == '#' && (rest[i-1] == ' ' || rest[i-1] == '\t') {
			return strings.TrimSpace(rest[:i]), true
		}
	}
	return rest, true
}
