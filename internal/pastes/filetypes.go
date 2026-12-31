package pastes

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// File name and media type helpers for uploads (the Java server's FileTypes).

var mediaTypePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,62}/[a-z0-9][a-z0-9!#$&^_.+-]{0,62}$`)

// DetectInlineImage returns the raster image type found from a file's first bytes (PNG, JPEG, GIF, WebP), or "".
// Only these types are ever served inline. SVG is left out on purpose because it can carry script.
func DetectInlineImage(head []byte) string {
	n := len(head)
	switch {
	case n >= 8 && head[0] == 0x89 && string(head[1:4]) == "PNG" && head[4] == 0x0D && head[5] == 0x0A && head[6] == 0x1A && head[7] == 0x0A:
		return "image/png"
	case n >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF:
		return "image/jpeg"
	case n >= 6 && (string(head[:6]) == "GIF87a" || string(head[:6]) == "GIF89a"):
		return "image/gif"
	case n >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// CleanMediaType keeps a declared media type only if it is well formed; parameters such as charset are dropped.
// It returns "" for anything else.
func CleanMediaType(declared string) string {
	t, _, _ := strings.Cut(declared, ";")
	t = strings.ToLower(strings.TrimSpace(t))
	if mediaTypePattern.MatchString(t) {
		return t
	}
	return ""
}

// javaLen is the length of s in UTF-16 code units, as Java's String.length() counts.
func javaLen(s string) int { return len(utf16.Encode([]rune(s))) }

// CleanFileName strips any directory part, control characters and characters that cause trouble in headers or file
// systems. A missing name becomes "file"; names are cut to 200 characters, keeping a short extension.
func CleanFileName(name string, present bool) string {
	if !present {
		return "file"
	}
	n := strings.ReplaceAll(name, "\\", "/")
	n = n[strings.LastIndex(n, "/")+1:]
	var sb strings.Builder
	for _, r := range n {
		if r < 0x20 || r == 0x7F || r == '"' || r == '<' || r == '>' || r == ':' || r == '|' || r == '?' || r == '*' ||
			(r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			sb.WriteByte('_')
		} else {
			sb.WriteRune(r)
		}
	}
	n = javaTrim(sb.String())
	for strings.HasPrefix(n, ".") {
		n = n[1:]
	}
	if n == "" {
		n = "file"
	}
	if javaLen(n) > 200 {
		u := utf16.Encode([]rune(n))
		ext := []uint16{}
		if dot := lastIndexUnit(u, '.'); dot > 0 && len(u)-dot <= 16 {
			ext = u[dot:]
		}
		n = string(utf16.Decode(u[:200-len(ext)])) + string(utf16.Decode(ext))
	}
	return n
}

func lastIndexUnit(u []uint16, c uint16) int {
	for i := len(u) - 1; i >= 0; i-- {
		if u[i] == c {
			return i
		}
	}
	return -1
}

// javaTrim removes leading and trailing characters <= U+0020, as Java's String.trim() does.
func javaTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
}

// ContentDisposition builds a Content-Disposition value with an ASCII fallback name and the full UTF-8 name
// (RFC 6266 / RFC 8187).
func ContentDisposition(dispType, fileName string) string {
	var ascii strings.Builder
	for _, r := range fileName {
		switch {
		case r >= 0x20 && r < 0x7F && r != '"' && r != '\\' && r != ';':
			ascii.WriteRune(r)
		case r > 0xFFFF:
			// Java replaces each UTF-16 unit, so characters outside the BMP give two underscores
			ascii.WriteString("__")
		default:
			ascii.WriteByte('_')
		}
	}
	var enc strings.Builder
	for i := 0; i < len(fileName); i++ {
		c := fileName[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			enc.WriteByte(c)
		} else {
			fmt.Fprintf(&enc, "%%%02X", c)
		}
	}
	return dispType + `; filename="` + ascii.String() + `"; filename*=UTF-8''` + enc.String()
}

// latin1IfInvalid reads a header value that isn't valid UTF-8 as ISO-8859-1, as the Java server's multipart
// parser did; valid UTF-8 (what browsers send) is kept as is.
func latin1IfInvalid(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	r := make([]rune, len(s))
	for i := 0; i < len(s); i++ {
		r[i] = rune(s[i])
	}
	return string(r)
}
