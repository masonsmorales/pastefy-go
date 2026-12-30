package config

import "strings"

// ParseEnvFile reads a .env file with the same rules as the Java server's reader:
//
//   - blank lines are skipped and each line is trimmed
//   - KEY=value; text after "#" in an unquoted value is a comment, and spaces before it are dropped
//   - a value in double quotes keeps "#" and spaces; \" and \\ are unescaped; a "#" comment may follow the closing
//     quote, with or without spaces between (the Java reader refused a space there and ignored the whole file)
//   - a key containing "#" before "=" makes the part before "#" an empty variable
//   - single quotes are kept as part of the value (Validate removes them for validated settings)
//
// It returns false when a quoted key or value isn't closed or is followed by more text, as the Java reader did.
func ParseEnvFile(source string) (map[string]string, bool) {
	result := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(source, "\r", ""), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var key string
		if strings.HasPrefix(line, "\"") {
			q, ok := parseQuotes(line)
			if !ok {
				return nil, false
			}
			line = strings.TrimSpace(line[len(q):])
			key = unescape(q)
			if strings.HasPrefix(line, "#") {
				result[key] = ""
				continue
			}
			if !strings.HasPrefix(line, "=") {
				return nil, false
			}
			line = line[1:]
		} else {
			key, _, _ = strings.Cut(line, "=")
			if strings.Contains(key, "#") {
				before, _, _ := strings.Cut(key, "#")
				result[before] = ""
				continue
			}
			if len(line) <= len(key) {
				// "KEY" with no "=": the Java reader failed on this line; treat it as empty
				result[key] = ""
				continue
			}
			line = line[len(key)+1:]
			if line == "" {
				result[key] = ""
				continue
			}
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "\"") {
			q, ok := parseQuotes(line)
			if !ok {
				return nil, false
			}
			rest := strings.TrimSpace(line[len(q):])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, false
			}
			result[key] = unescape(q)
			continue
		}
		value, _, _ := strings.Cut(line, "#")
		// Spaces before the comment aren't part of the value (the Java reader kept them, so DATABASE_NAME=x # note
		// gave "x ")
		result[key] = strings.TrimSpace(value)
	}
	return result, true
}

// parseQuotes returns the quoted prefix of s, quotes included.
func parseQuotes(s string) (string, bool) {
	if s == "" || s[0] != '"' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		if s[i] == '"' {
			return s[:i+1], true
		}
		if s[i] != '\\' {
			continue
		}
		if i+1 == len(s) {
			return "", false
		}
		if s[i+1] == '"' {
			i++
		}
	}
	return "", false
}

// unescape keeps the Java reader's behaviour: the surrounding quotes stay part of the value (the validator removes
// them for the settings it checks), and \" and \\ are unescaped.
func unescape(q string) string {
	return strings.ReplaceAll(strings.ReplaceAll(q, `\"`, `"`), `\\`, `\`)
}
