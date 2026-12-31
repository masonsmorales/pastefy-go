package pastes

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// File uploads. A file becomes a paste of type FILE, so it has the same title, tags, visibility, expiry, folder,
// comments and stars as a text paste. The bytes are stored in the upload directory and are only ever sent back as
// a download, except raster images (checked by their first bytes) that the paste page previews.

const (
	// formOverhead is room for the multipart framing and the small text fields that come with the file.
	formOverhead   = 64 * 1024
	maxFieldBytes  = 16 * 1024
	maxUploadTags  = 20
	maxTagLength   = 30
	headBytes      = 16
	uploadCopySize = 64 * 1024
)

func tooLarge(a *app.App) error {
	return httpx.Errorf(413, "The file is larger than this server's limit of %s", config.HumanSize(a.Files.MaxSize()))
}

// limitedReader fails once more than limit bytes have been read, so an upload without Content-Length is bounded too.
type limitedReader struct {
	r        io.Reader
	left     int64
	exceeded bool
}

var errBodyTooLarge = errors.New("upload exceeds the size limit")

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.left -= int64(n)
	if l.left < 0 {
		l.exceeded = true
		return n, errBodyTooLarge
	}
	return n, err
}

// multipartBoundary returns the boundary of a multipart/form-data Content-Type, or "" when there is none.
func multipartBoundary(contentType string) string {
	if contentType == "" {
		return ""
	}
	parts := strings.Split(contentType, ";")
	if !strings.EqualFold(strings.TrimSpace(parts[0]), "multipart/form-data") {
		return ""
	}
	for _, p := range parts[1:] {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(strings.ToLower(p), "boundary=") {
			b := strings.TrimSpace(p[9:])
			if strings.HasPrefix(b, `"`) && strings.HasSuffix(b, `"`) && len(b) >= 2 {
				b = b[1 : len(b)-1]
			}
			if b == "" || len(b) > 70 {
				return ""
			}
			return b
		}
	}
	return ""
}

// headerDirectives splits a header value like the Java router's HeaderValue: the value before the first ";", then
// key=value directives with surrounding quotes removed.
func headerDirectives(source string) (string, map[string]string) {
	spl := strings.Split(source, ";")
	d := map[string]string{}
	for _, s := range spl[1:] {
		k, v, _ := strings.Cut(strings.TrimSpace(s), "=")
		if strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2 {
			v = v[1 : len(v)-1]
		}
		d[k] = v
	}
	return strings.TrimSpace(spl[0]), d
}

// splitParams splits a Content-Disposition value at semicolons outside quotes.
func splitParams(header string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for i := 0; i < len(header); i++ {
		c := header[i]
		if c == '"' && (i == 0 || header[i-1] != '\\') {
			quoted = !quoted
		}
		if c == ';' && !quoted {
			out = append(out, cur.String())
			cur.Reset()
		} else {
			cur.WriteByte(c)
		}
	}
	return append(out, cur.String())
}

// uploadFileName reads the file name from a part's Content-Disposition: filename* (RFC 8187) wins, then filename.
// The second result is false when the part names no file.
func uploadFileName(disposition string) (string, bool) {
	if disposition == "" {
		return "", false
	}
	plain, havePlain := "", false
	for _, piece := range splitParams(disposition) {
		p := strings.TrimSpace(piece)
		lower := strings.ToLower(p)
		switch {
		case strings.HasPrefix(lower, "filename*="):
			v := p[10:]
			if q := strings.Index(v, "''"); q >= 0 {
				if dec, err := url.QueryUnescape(strings.ReplaceAll(v[q+2:], "+", "%2B")); err == nil {
					return strings.ToValidUTF8(dec, "\uFFFD"), true
				}
			}
		case strings.HasPrefix(lower, "filename="):
			v := strings.TrimSpace(p[9:])
			if strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2 {
				v = strings.ReplaceAll(strings.ReplaceAll(v[1:len(v)-1], `\"`, `"`), `\\`, `\`)
			}
			plain, havePlain = v, true
		}
	}
	if havePlain {
		return latin1IfInvalid(plain), true
	}
	return "", false
}

// readField reads a small text form field.
func readField(name string, r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxFieldBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxFieldBytes {
		return "", httpx.Errorf(400, "Form field \"%s\" is too long", name)
	}
	return strings.ToValidUTF8(string(b), "\uFFFD"), nil
}

// parseUploadVisibility reads the visibility field; empty means PUBLIC.
func parseUploadVisibility(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return store.VisibilityPublic, nil
	}
	v := strings.ToUpper(strings.TrimSpace(value))
	switch v {
	case store.VisibilityPublic, store.VisibilityUnlisted, store.VisibilityPrivate:
		return v, nil
	}
	return "", httpx.Errorf(400, "Visibility must be PUBLIC, UNLISTED or PRIVATE")
}

// uploadedFile is the file part, copied to a temp file while counting, hashing and keeping its first bytes.
type uploadedFile struct {
	tempPath    string
	name        string
	contentType string
	size        int64
	sha256      string
	head        []byte
	tooLarge    bool
}

// upload is POST /api/v2/paste/file.
func upload(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if c.AuthKey != nil && !c.AuthKey.HasAnyPermission("pastes:create", "pastes:write") {
			return nil, httpx.PermissionsDenied()
		}
		if !a.Files.Enabled() {
			return nil, httpx.Errorf(403, "File uploads are turned off on this server")
		}
		boundary := multipartBoundary(c.Header("Content-Type"))
		if boundary == "" {
			return nil, httpx.Errorf(400, "Send the file as multipart/form-data in a field named \"file\"")
		}
		limit := a.Files.MaxSize() + formOverhead
		if declared := c.R.Header.Get("Content-Length"); declared != "" {
			n, err := strconv.ParseInt(strings.TrimSpace(declared), 10, 64)
			if err != nil {
				return nil, httpx.Errorf(400, "Invalid Content-Length")
			}
			if n > limit {
				return nil, tooLarge(a)
			}
		}

		var file *uploadedFile
		defer func() {
			if file != nil && file.tempPath != "" {
				os.Remove(file.tempPath)
			}
		}()
		body := &limitedReader{r: c.R.Body, left: limit}
		mr := multipart.NewReader(body, boundary)

		var (
			partErr                                error // the first problem with a part, reported once the body is read
			title, visibility, folderKey, expireAt *string
			tags                                   []string
			seenTag                                = map[string]bool{}
		)
		for seen := 0; ; seen++ {
			part, err := mr.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				if body.exceeded {
					return nil, tooLarge(a)
				}
				if seen == 0 {
					// No boundary at all: the Java server's parser found no parts
					break
				}
				return nil, httpx.Errorf(400, "The upload could not be read")
			}
			_, disp := headerDirectives(part.Header.Get("Content-Disposition"))
			name, hasName := disp["name"]
			if !hasName || part.Header.Get("Content-Disposition") == "" {
				if _, err := io.Copy(io.Discard, part); err != nil {
					return nil, readFailure(a, body)
				}
				continue
			}
			if name == "file" {
				if file != nil {
					if partErr == nil {
						partErr = httpx.Errorf(400, "Upload one file at a time")
					}
					if _, err := io.Copy(io.Discard, part); err != nil {
						return nil, readFailure(a, body)
					}
					continue
				}
				f, err := receiveFile(a, part)
				file = f
				if err != nil {
					if body.exceeded || errors.Is(err, errBodyTooLarge) {
						return nil, tooLarge(a)
					}
					if errors.Is(err, errTempFile) {
						return nil, err
					}
					return nil, httpx.Errorf(400, "The upload could not be read")
				}
				continue
			}
			value, err := readField(name, part)
			if err != nil {
				var he *httpx.Error
				if errors.As(err, &he) {
					if partErr == nil {
						partErr = he
					}
					if _, err := io.Copy(io.Discard, part); err != nil {
						return nil, readFailure(a, body)
					}
					continue
				}
				return nil, readFailure(a, body)
			}
			v := value
			switch name {
			case "title":
				title = &v
			case "visibility":
				visibility = &v
			case "folder":
				folderKey = &v
			case "expire_at":
				expireAt = &v
			case "tags", "tags[]":
				for _, t := range strings.Split(value, ",") {
					tag := javaTrim(t)
					if tag == "" {
						continue
					}
					tag = cutJava(tag, maxTagLength)
					if len(tags) < maxUploadTags && !seenTag[tag] {
						seenTag[tag] = true
						tags = append(tags, tag)
					}
				}
			}
		}
		if body.exceeded {
			return nil, tooLarge(a)
		}
		if partErr != nil {
			return nil, partErr
		}
		if file == nil {
			return nil, httpx.Errorf(400, "Choose a file to upload (form field \"file\")")
		}
		if file.tooLarge {
			return nil, tooLarge(a)
		}
		if file.size == 0 {
			return nil, httpx.Errorf(400, "The file is empty")
		}

		p := store.NewPaste()
		p.Type = store.Ptr(store.PasteTypeFile)
		if title == nil || strings.TrimSpace(*title) == "" {
			p.Title = store.Ptr(file.name)
		} else {
			p.Title = store.Ptr(javaTrim(*title))
		}
		p.SetFileMetadata(file.size, file.sha256)
		p.Encrypted = store.Ptr(false)
		vis := ""
		if visibility != nil {
			vis = *visibility
		}
		v, err := parseUploadVisibility(vis)
		if err != nil {
			return nil, err
		}
		p.Visibility = &v
		// Only the owner can open a private file, so a file with no owner can't be private
		if c.User == nil && v == store.VisibilityPrivate {
			return nil, httpx.Errorf(400, "Sign in to upload a private file, or choose Unlisted to share it by link")
		}
		if c.User != nil {
			p.UserID = store.Ptr(c.User.ID)
			if folderKey != nil && strings.TrimSpace(*folderKey) != "" {
				if f := a.Store.FolderByKey(*folderKey); f != nil && store.Deref(f.UserID) == c.User.ID {
					p.Folder = f.Key
				}
			}
		}
		if expireAt != nil && strings.TrimSpace(*expireAt) != "" {
			if err := setExpireAt(a, p, *expireAt); err != nil {
				return nil, err
			}
		}
		if err := a.Store.SavePaste(p); err != nil {
			return nil, err
		}

		storagePath, err := a.Files.Store(file.tempPath, p.Key)
		if err == nil {
			file.tempPath = ""
			now := store.Now()
			pf := &store.PasteFile{
				Paste: store.Ptr(p.Key), FileName: store.Ptr(file.name), Size: store.Ptr(file.size),
				SHA256: p.Hash, StoragePath: store.Ptr(storagePath), CreatedAt: now, UpdatedAt: now,
			}
			if file.contentType != "" {
				pf.ContentType = store.Ptr(file.contentType)
			}
			if t := DetectInlineImage(file.head); t != "" {
				pf.DetectedType = store.Ptr(t)
			}
			err = a.DB.Insert("paste_files", pf)
			if err != nil {
				a.Files.Delete(storagePath)
			}
		}
		if err != nil {
			log.Printf("saving the uploaded file of paste %s failed: %v", p.Key, err)
			a.Store.DeletePaste(p)
			return nil, httpx.Errorf(500, "The file could not be saved")
		}

		for _, tag := range tags {
			a.Store.AddTag(p, tag)
		}
		return CreatePasteResponse{Success: true, Paste: resp.PasteFor(a, c, p, true, true)}, nil
	}
}

func readFailure(a *app.App, body *limitedReader) error {
	if body.exceeded {
		return tooLarge(a)
	}
	return httpx.Errorf(400, "The upload could not be read")
}

var errTempFile = errors.New("temp file")

// receiveFile copies the file part to a temp file. Bytes beyond the size limit are read but not kept.
func receiveFile(a *app.App, part *multipart.Part) (*uploadedFile, error) {
	disposition := part.Header.Get("Content-Disposition")
	rawName, hasName := uploadFileName(disposition)
	ct, _ := headerDirectives(part.Header.Get("Content-Type"))
	f := &uploadedFile{name: CleanFileName(rawName, hasName)}
	if part.Header.Get("Content-Type") != "" {
		f.contentType = CleanMediaType(ct)
	}
	tmp, err := a.Files.NewTempFile()
	if err != nil {
		log.Printf("creating an upload temp file failed: %v", err)
		return f, errors.Join(errTempFile, httpx.Errorf(500, "The file could not be saved"))
	}
	f.tempPath = tmp.Name()
	defer tmp.Close()
	h := sha256.New()
	max := a.Files.MaxSize()
	buf := make([]byte, uploadCopySize)
	for {
		n, rerr := part.Read(buf)
		if n > 0 {
			f.size += int64(n)
			if f.size > max {
				f.tooLarge = true
			}
			if !f.tooLarge {
				if len(f.head) < headBytes {
					f.head = append(f.head, buf[:min(n, headBytes-len(f.head))]...)
				}
				h.Write(buf[:n])
				if _, werr := tmp.Write(buf[:n]); werr != nil {
					log.Printf("writing an upload temp file failed: %v", werr)
					return f, errors.Join(errTempFile, httpx.Errorf(500, "The file could not be saved"))
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return f, rerr
		}
	}
	f.sha256 = hex.EncodeToString(h.Sum(nil))
	return f, nil
}

// fileDownload is GET /api/v2/paste/{id}/file. A key without pastes:read reads like a signed-out visitor.
func fileDownload(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		user := pasteReader(c)
		p := a.Store.PasteByKey(c.Param("id"))
		if p == nil || !p.IsFile() {
			return nil, httpx.NotFound()
		}
		if p.IsPrivate() && !p.OwnedBy(user) {
			return nil, httpx.PastePrivate()
		}
		if p.IsPublic() && !p.OwnedBy(user) {
			addInterest(a, p, 1)
		}
		return sendFile(a, c, p, strings.EqualFold(c.Query("inline"), "true"))
	}
}

// sendFile writes the file of a FILE paste with headers that stop browsers from running or rendering it as part of
// the app: always a download, except verified raster images when inline is asked for.
func sendFile(a *app.App, c *httpx.Ctx, p *store.Paste, inline bool) (any, error) {
	f := a.Store.PasteFileFor(p.Key)
	if f == nil {
		return nil, httpx.NotFound()
	}
	in, err := a.Files.Open(store.Deref(f.StoragePath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, httpx.NotFound()
		}
		return nil, httpx.Errorf(500, "The file could not be read")
	}
	defer in.Close()
	showInline := inline && f.DetectedType != nil
	c.SetHeader("X-Content-Type-Options", "nosniff")
	c.SetHeader("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
	c.SetHeader("Cross-Origin-Resource-Policy", "same-origin")
	c.SetHeader("Referrer-Policy", "no-referrer")
	if p.IsPrivate() {
		c.SetHeader("Cache-Control", "private, no-store")
	} else {
		c.SetHeader("Cache-Control", "private, no-cache")
	}
	disp, ct := "attachment", "application/octet-stream"
	if showInline {
		disp, ct = "inline", *f.DetectedType
	}
	c.SetHeader("Content-Disposition", ContentDisposition(disp, store.Deref(f.FileName)))
	c.SetHeader("Content-Type", ct)
	if f.Size != nil {
		c.SetHeader("Content-Length", strconv.FormatInt(*f.Size, 10))
	}
	c.W.WriteHeader(200)
	c.MarkWritten()
	if c.R.Method != "HEAD" {
		if _, err := io.Copy(c.W, in); err != nil {
			log.Printf("sending the file of paste %s failed: %v", p.Key, err)
		}
	}
	return nil, nil
}
