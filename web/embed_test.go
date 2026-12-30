package web

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestFS(t *testing.T) {
	site := FS()
	if site == nil {
		t.Fatal("FS() returned nil")
	}
	// FS is rooted at dist/app: the placeholder README beside it isn't served
	for _, name := range []string{"README.txt", "dist/README.txt", "app/index.html", "../embed.go"} {
		if _, err := fs.Stat(site, name); err == nil {
			t.Errorf("%s is reachable through FS()", name)
		}
	}
	if FS() == nil {
		t.Error("second call returned nil")
	}

	data, err := fs.ReadFile(site, "index.html")
	if errors.Is(err, fs.ErrNotExist) {
		// web/dist/app is ignored by git and only exists after `npm run build`; the server builds and runs without it
		t.Skip("web/dist/app/index.html isn't built; skipping the content checks")
	}
	if err != nil {
		t.Fatal(err)
	}
	html := string(data)
	for _, marker := range []string{"/*PASTEFY_PLUGINS*/", "<!--CUSTOM_HEADERS-->", "<!--CUSTOM_BODY-->"} {
		if !strings.Contains(html, marker) {
			t.Errorf("index.html has no %s placeholder (SetupWeb fills it in)", marker)
		}
	}
	if st, err := fs.Stat(site, "assets"); err != nil || !st.IsDir() {
		t.Errorf("assets/ missing from the built web app: %v", err)
	}
}

func TestEmbeddedPlaceholder(t *testing.T) {
	data, err := dist.ReadFile("dist/README.txt")
	if err != nil {
		t.Fatalf("the placeholder that keeps web/dist in git isn't embedded: %v", err)
	}
	if !strings.Contains(string(data), "web/dist/app") {
		t.Errorf("README.txt: %q", data)
	}
}
