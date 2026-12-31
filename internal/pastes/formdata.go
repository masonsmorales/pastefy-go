package pastes

import (
	"encoding/json"
	"io"
	"mime/multipart"
	"strings"
	"unicode/utf16"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// formDataMaxBody bounds a curl-style upload (the paste content column holds 16 MB).
const formDataMaxBody = 64 << 20

// multiPasteElement is one file of a MULTI_PASTE.
type multiPasteElement struct {
	Name     string `json:"name"`
	Contents string `json:"contents"`
}

// asciicastResponse is the answer to POST /api/asciicasts (what the asciinema client expects).
type asciicastResponse struct {
	URL     string `json:"url"`
	Message string `json:"message"`
}

// javaStringHash is Java's String.hashCode.
func javaStringHash(s string) int32 {
	var h int32
	for _, u := range utf16.Encode([]rune(s)) {
		h = 31*h + int32(u)
	}
	return h
}

// javaHashMapOrder returns distinct keys in the order a java.util.HashMap with default settings iterates them, so
// multi-pastes list their files in the same order as the Java server did.
func javaHashMapOrder(keys []string) []string {
	capacity := 16
	for float64(len(keys)) > float64(capacity)*0.75 {
		capacity *= 2
	}
	buckets := make([][]string, capacity)
	for _, k := range keys {
		h := uint32(javaStringHash(k))
		h ^= h >> 16
		i := int(h & uint32(capacity-1))
		buckets[i] = append(buckets[i], k)
	}
	out := make([]string, 0, len(keys))
	for _, b := range buckets {
		out = append(out, b...)
	}
	return out
}

// formDataPaste is POST / and POST /api/asciicasts: curl -F 'f=@file' creates a paste from one file (or a
// multi-paste from several) and answers with its address.
func formDataPaste(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if checkRequestBody(a, c) {
			return nil, nil
		}
		asciicast := c.R.URL.Path == "/api/asciicasts"
		values := map[string]string{}
		var order []string
		if boundary := multipartBoundary(c.Header("Content-Type")); boundary != "" {
			mr := multipart.NewReader(io.LimitReader(c.R.Body, formDataMaxBody), boundary)
			for {
				part, err := mr.NextRawPart()
				if err != nil {
					break
				}
				_, disp := headerDirectives(part.Header.Get("Content-Disposition"))
				name, ok := disp["name"]
				b, rerr := io.ReadAll(part)
				if rerr != nil {
					break
				}
				if !ok {
					continue
				}
				if _, dup := values[name]; !dup {
					order = append(order, name)
				}
				values[name] = strings.ToValidUTF8(string(b), "\uFFFD")
			}
		}
		if len(values) == 0 {
			return "No file given. curl -F 'f=@filename' pastefy.app\n", nil
		}

		p := store.NewPaste()
		if c.User != nil {
			p.UserID = store.Ptr(c.User.ID)
		}
		single := len(values) == 1
		if single {
			name := order[0]
			p.SetContent(values[name])
			if asciicast {
				p.Title = store.Ptr(name + ".cast")
			} else {
				p.Title = store.Ptr(name)
			}
			p.Type = store.Ptr(store.PasteTypePaste)
		} else {
			p.Type = store.Ptr(store.PasteTypeMultiPaste)
			elements := []multiPasteElement{}
			for _, name := range javaHashMapOrder(order) {
				elements = append(elements, multiPasteElement{Name: name, Contents: values[name]})
			}
			b, _ := json.Marshal(elements)
			p.SetContent(string(b))
		}
		if err := checkPasteSize(a, store.Deref(p.Content)); err != nil {
			return nil, err
		}
		if err := a.Store.SavePaste(p); err != nil {
			return nil, err
		}
		if single && asciicast {
			// The Java server tagged the paste before saving it; tags are stored by key, so after is the same
			a.Store.AddTag(p, "asciicast")
			a.Store.AddTag(p, "asciinema")
		}
		host := c.R.Host
		if asciicast {
			return asciicastResponse{URL: host + "/" + p.Key, Message: "Created paste on https://" + host + "/" + p.Key}, nil
		}
		return "https://" + host + "/" + p.Key + "\n", nil
	}
}
