package pastes

import (
	"reflect"
	"strings"
	"testing"
)

func TestDetectInlineImage(t *testing.T) {
	cases := []struct {
		head []byte
		want string
	}{
		{[]byte("\x89PNG\r\n\x1a\n\x00\x00"), "image/png"},
		{[]byte("\x89PNG\r\n\x1a"), ""}, // too short
		{[]byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg"},
		{[]byte{0xFF, 0xD8}, ""},
		{[]byte("GIF87a..."), "image/gif"},
		{[]byte("GIF89a<script>"), "image/gif"},
		{[]byte("GIF90a"), ""},
		{[]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), "image/webp"},
		{[]byte("RIFF\x00\x00\x00\x00WAVE"), ""},
		{[]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), ""},
		{[]byte("<html>"), ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := DetectInlineImage(c.head); got != c.want {
			t.Errorf("DetectInlineImage(%q) = %q, want %q", c.head, got, c.want)
		}
	}
}

func TestCleanMediaType(t *testing.T) {
	cases := map[string]string{
		"text/plain":                "text/plain",
		"Text/Plain; charset=utf-8": "text/plain",
		" image/svg+xml ":           "image/svg+xml",
		"application/vnd.ms-excel":  "application/vnd.ms-excel",
		"":                          "",
		"text":                      "",
		"text/plain/x":              "",
		"te xt/plain":               "",
		"text/<script>":             "",
		"/plain":                    "",
	}
	for in, want := range cases {
		if got := CleanMediaType(in); got != want {
			t.Errorf("CleanMediaType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanFileName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"hello.txt", "hello.txt"},
		{"../../etc/passwd", "passwd"},
		{`C:\Users\me\report.pdf`, "report.pdf"},
		{"dir/", "file"},
		{"...hidden", "hidden"},
		{"  spaced name.txt  ", "spaced name.txt"},
		{`a"b<c>d:e|f?g*h.txt`, "a_b_c_d_e_f_g_h.txt"},
		{"tab\there", "tab_here"},
		{"evil\u202Etxt.exe", "evil_txt.exe"},
		{"résumé 日本.txt", "résumé 日本.txt"},
		{"", "file"},
	}
	for _, c := range cases {
		if got := CleanFileName(c.in, true); got != c.want {
			t.Errorf("CleanFileName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := CleanFileName("", false); got != "file" {
		t.Errorf("missing name = %q, want file", got)
	}
	long := strings.Repeat("a", 250) + ".tar.gz"
	got := CleanFileName(long, true)
	if len(got) != 200 || !strings.HasSuffix(got, ".gz") {
		t.Errorf("long name cut to %d chars (%q...), want 200 ending .gz", len(got), got[len(got)-5:])
	}
	// An extension longer than 15 characters isn't kept
	got = CleanFileName(strings.Repeat("b", 210)+"."+strings.Repeat("x", 20), true)
	if got != strings.Repeat("b", 200) {
		t.Errorf("long extension: got %q", got)
	}
}

func TestContentDisposition(t *testing.T) {
	cases := []struct{ typ, name, want string }{
		{"attachment", "hello.txt", `attachment; filename="hello.txt"; filename*=UTF-8''hello.txt`},
		{"inline", "dot.png", `inline; filename="dot.png"; filename*=UTF-8''dot.png`},
		{"attachment", "résumé 日本.txt", `attachment; filename="r_sum_ __.txt"; filename*=UTF-8''r%C3%A9sum%C3%A9%20%E6%97%A5%E6%9C%AC.txt`},
		{"attachment", `a;b\c.txt`, `attachment; filename="a_b_c.txt"; filename*=UTF-8''a%3Bb%5Cc.txt`},
		{"attachment", "😀.txt", `attachment; filename="__.txt"; filename*=UTF-8''%F0%9F%98%80.txt`},
	}
	for _, c := range cases {
		if got := ContentDisposition(c.typ, c.name); got != c.want {
			t.Errorf("ContentDisposition(%q, %q) =\n %s\nwant\n %s", c.typ, c.name, got, c.want)
		}
	}
}

func TestUploadFileName(t *testing.T) {
	cases := []struct {
		disp string
		want string
		ok   bool
	}{
		{`form-data; name="file"; filename="hello.txt"`, "hello.txt", true},
		{`form-data; name="file"; filename="a\"b.txt"`, `a"b.txt`, true},
		{`form-data; name="file"; filename="semi;colon.txt"`, "semi;colon.txt", true},
		{`form-data; name="file"; filename*=UTF-8''r%C3%A9sum%C3%A9.txt; filename="resume.txt"`, "résumé.txt", true},
		{`form-data; name="file"; filename="resume.txt"; filename*=UTF-8''r%C3%A9sum%C3%A9+1.txt`, "résumé+1.txt", true},
		{`form-data; name="file"; filename*=UTF-8''bad%zz; filename="plain.txt"`, "plain.txt", true},
		{"form-data; name=\"file\"; filename=\"r\xc3\xa9sum\xc3\xa9.txt\"", "résumé.txt", true},
		{"form-data; name=\"file\"; filename=\"caf\xe9.txt\"", "café.txt", true},
		{`form-data; name="file"`, "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := uploadFileName(c.disp)
		if got != c.want || ok != c.ok {
			t.Errorf("uploadFileName(%q) = %q, %v; want %q, %v", c.disp, got, ok, c.want, c.ok)
		}
	}
}

func TestMultipartBoundary(t *testing.T) {
	cases := map[string]string{
		"multipart/form-data; boundary=abc":                        "abc",
		`multipart/form-data; boundary="a b"`:                      "a b",
		"Multipart/Form-Data;charset=utf-8;BOUNDARY=x":             "x",
		"multipart/form-data":                                      "",
		"multipart/form-data; boundary=":                           "",
		"multipart/form-data; boundary=" + strings.Repeat("x", 71): "",
		"multipart/mixed; boundary=abc":                            "",
		"application/json":                                         "",
		"":                                                         "",
	}
	for in, want := range cases {
		if got := multipartBoundary(in); got != want {
			t.Errorf("multipartBoundary(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanTags(t *testing.T) {
	s := func(v string) *string { return &v }
	got := CleanTags([]*string{s("java"), s(" java "), s("this-tag-is-way-longer-than-thirty-characters"), s(""), nil, s("a\u0007b"), s("tab\tin"), s("   ")})
	want := []string{"java", "this-tag-is-way-longer-than-th", "ab", "tabin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CleanTags = %q, want %q", got, want)
	}
	// Cutting to 30 characters trims again
	if got := CleanTags([]*string{s(strings.Repeat("x", 29) + " yz")}); !reflect.DeepEqual(got, []string{strings.Repeat("x", 29)}) {
		t.Errorf("cut then trim: %q", got)
	}
	var many []*string
	for i := 0; i < 25; i++ {
		many = append(many, s(strings.Repeat("t", i+1)))
	}
	if got := CleanTags(many); len(got) != 20 {
		t.Errorf("CleanTags kept %d tags, want 20", len(got))
	}
	if got := CleanTags(nil); got == nil || len(got) != 0 {
		t.Errorf("CleanTags(nil) = %#v, want an empty list", got)
	}
}

func TestCutJava(t *testing.T) {
	if got := cutJava("abcdef", 3); got != "abc" {
		t.Errorf("got %q", got)
	}
	// "😀" is two UTF-16 units; it is never split in half
	if got := cutJava("ab😀cd", 3); got != "ab" {
		t.Errorf("got %q", got)
	}
	if got := cutJava("ab😀cd", 4); got != "ab😀" {
		t.Errorf("got %q", got)
	}
	if got := cutJava("short", 30); got != "short" {
		t.Errorf("got %q", got)
	}
}

func TestJavaHashMapOrder(t *testing.T) {
	// The order the Java server stored for curl -F f=@.. -F g=@.. -F zz=@.. -F Abc=@.. (checked on the reference
	// server)
	if got := javaHashMapOrder([]string{"f", "g", "zz", "Abc"}); !reflect.DeepEqual(got, []string{"zz", "Abc", "f", "g"}) {
		t.Errorf("order = %q", got)
	}
	if got := javaStringHash("Abc"); got != 65602 {
		t.Errorf("hash(Abc) = %d", got)
	}
	if got := javaStringHash("polygenelubricants"); got != -2147483648 {
		t.Errorf("hash overflow = %d", got)
	}
	// More than 12 keys grow the table to 32 buckets
	keys := []string{}
	for i := 0; i < 13; i++ {
		keys = append(keys, string(rune('a'+i)))
	}
	if got := javaHashMapOrder(keys); len(got) != 13 || got[0] != "a" {
		t.Errorf("order of 13 single letters = %q", got)
	}
}

func TestCommentValidate(t *testing.T) {
	i := func(v int) *int { return &v }
	s := func(v string) *string { return &v }
	cases := []struct {
		req  createCommentRequest
		want string
	}{
		{createCommentRequest{Content: s("ok")}, ""},
		{createCommentRequest{Content: s("ok"), LineFrom: i(1), LineTo: i(1000)}, ""},
		{createCommentRequest{}, "Comment content is required"},
		{createCommentRequest{Content: s("  \n ")}, "Comment content is required"},
		{createCommentRequest{Content: s(strings.Repeat("x", 2001))}, "Comment content must not exceed 2000 characters"},
		{createCommentRequest{Content: s(" " + strings.Repeat("x", 2000) + " ")}, ""},
		{createCommentRequest{Content: s("x"), LineTo: i(2)}, "line_to requires line_from"},
		{createCommentRequest{Content: s("x"), LineFrom: i(0)}, "line_from must be positive"},
		{createCommentRequest{Content: s("x"), LineFrom: i(5), LineTo: i(4)}, "line_to must not be smaller than line_from"},
		{createCommentRequest{Content: s("x"), LineFrom: i(1), LineTo: i(1001)}, "Comment line ranges must not exceed 1000 lines"},
	}
	for _, c := range cases {
		err := c.req.Validate()
		got := ""
		if err != nil {
			got = strings.TrimPrefix(err.Error(), "HTTPException: ")
		}
		if got != c.want {
			t.Errorf("Validate(%+v) = %q, want %q", c.req, got, c.want)
		}
	}
}

func TestThumbnailLines(t *testing.T) {
	got := thumbnailLines("a\r\n\tb\nc\nd\ne\nf\n")
	if !reflect.DeepEqual(got, []string{"a", " b", "c", "d", "e"}) {
		t.Errorf("lines = %q", got)
	}
	if got := thumbnailLines("one\n\n\n"); !reflect.DeepEqual(got, []string{"one"}) {
		t.Errorf("trailing empty lines: %q", got)
	}
}

func TestParsePath(t *testing.T) {
	cmds, err := parsePath("M1 2H5V6L7 8C1 2 3 4 5 6Z M0 0 1 1")
	if err != nil {
		t.Fatal(err)
	}
	want := []pathCmd{
		{'M', []float64{1, 2}}, {'L', []float64{5, 2}}, {'L', []float64{5, 6}}, {'L', []float64{7, 8}},
		{'C', []float64{1, 2, 3, 4, 5, 6}}, {'Z', nil}, {'M', []float64{0, 0}}, {'L', []float64{1, 1}},
	}
	if !reflect.DeepEqual(cmds, want) {
		t.Errorf("parsePath = %v", cmds)
	}
	if _, err := parsePath("m1 2"); err == nil {
		t.Error("relative commands should be refused")
	}
	layers, err := parseLogo(logoSVG)
	if err != nil || len(layers) != 3 {
		t.Fatalf("parseLogo: %v (%d layers)", err, len(layers))
	}
}

func TestSEOHelpers(t *testing.T) {
	if got := pathSegment("a b+c*~é/"); got != "a%20b%2Bc*%7E%C3%A9%2F" {
		t.Errorf("pathSegment = %q", got)
	}
	if got := seoTruncate("abcdef", 5); got != "ab..." {
		t.Errorf("seoTruncate = %q", got)
	}
	if got := seoTruncate("日本語", 3); got != "日本語" {
		t.Errorf("seoTruncate = %q", got)
	}
	if got := collapse("  a \t\n b\x0Bc "); got != "a b c" {
		t.Errorf("collapse = %q", got)
	}
	if got := escapeHTML(`<a href="x">&'`); got != "&lt;a href=&quot;x&quot;&gt;&amp;'" {
		t.Errorf("escapeHTML = %q", got)
	}
	html := "<html><head><title>Pastefy</title>\n<!--META_TAGS--><meta name=\"x\"><!--META_TAGS_END--></head><body><div id=\"app\">\n</div></body></html>"
	got := prepareSEOHTML(html)
	want := "<html><head><title><!--TITLE_REPLACEMENT--></title>\n<!--META_TAGS_REPLACEMENT--></head><body><div id=\"app\"><!--SEO_CONTENT_REPLACEMENT--></div></body></html>"
	if got != want {
		t.Errorf("prepareSEOHTML =\n%s\nwant\n%s", got, want)
	}
	if got := prepareSEOHTML("<html><head><!--META_TAGS--><!--META_TAGS_END--></head><div id='app'></div></html>"); !strings.Contains(got, "<title><!--TITLE_REPLACEMENT--></title></head>") {
		t.Errorf("no <title>: %s", got)
	}
	if prepareSEOHTML("<html></html>") != "" || prepareSEOHTML("<!--META_TAGS--><!--META_TAGS_END--><div id=\"other\"></div>") != "" {
		t.Error("index.html without markers should give no template")
	}
	if got := pasteDescription("Paste", nil); got != "View this paste on Pastefy." {
		t.Errorf("description = %q", got)
	}
	if got := pasteDescription("x.go", &seoAuthor{username: "al"}); got != `View "x.go" by @al on Pastefy.` {
		t.Errorf("description = %q", got)
	}
}

func TestRenderThumbnailConcurrently(t *testing.T) {
	done := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func(i int) {
			_, err := RenderThumbnail(strings.Repeat("title ", i), []string{"line", "two"})
			done <- err
		}(i)
	}
	for i := 0; i < 4; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
