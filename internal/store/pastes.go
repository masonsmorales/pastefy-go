package store

import (
	"encoding/json"
	"log"
	"sync"
	"unicode/utf8"
)

const pasteSelect = "SELECT * FROM `pastefy_pastes`"

// NewPaste returns an unsaved paste with a random 8-character key and the Java server's defaults.
func NewPaste() *Paste {
	return &Paste{
		Key:              RandomString(8),
		Encrypted:        Ptr(false),
		Type:             Ptr(PasteTypePaste),
		Visibility:       Ptr(VisibilityPublic),
		StorageType:      Ptr(StorageDatabase),
		Version:          Ptr(0),
		IndexedInElastic: Ptr(false),
		Length:           Ptr(0),
	}
}

// PasteByKey returns the paste with the key, or nil.
func (s *Store) PasteByKey(key string) *Paste {
	var p Paste
	if err := s.DB.Get(&p, pasteSelect+" WHERE `key` = ? LIMIT 1", key); err != nil {
		if !IsNotFound(err) {
			log.Printf("paste lookup failed: %v", err)
		}
		return nil
	}
	return &p
}

// PasteByID returns the paste with the numeric id, or nil.
func (s *Store) PasteByID(id int) *Paste {
	var p Paste
	if err := s.DB.Get(&p, pasteSelect+" WHERE `id` = ? LIMIT 1", id); err != nil {
		return nil
	}
	return &p
}

// Pastes runs a query on pastefy_pastes; where starts with "WHERE" or "ORDER" or is empty.
func (s *Store) Pastes(where string, args ...any) []*Paste {
	var out []*Paste
	if err := s.DB.Select(&out, pasteSelect+" "+where, args...); err != nil {
		log.Printf("paste query failed: %v", err)
	}
	return out
}

// SetContent replaces the text and updates its size and SHA-256; the content is stored in the database again.
func (p *Paste) SetContent(content string) {
	p.Content = &content
	p.Length = Ptr(len(content))
	p.Hash = Ptr(SHA256Hex([]byte(content)))
	p.StorageType = Ptr(StorageDatabase)
	p.cachedContents = nil
}

// SetFileMetadata records an uploaded file's size and SHA-256 on a FILE paste.
func (p *Paste) SetFileMetadata(size int64, sha256 string) {
	p.Content = Ptr("")
	p.StorageType = Ptr(StorageDatabase)
	if size > 2147483647 {
		size = 2147483647
	}
	p.Length = Ptr(int(size))
	p.Hash = Ptr(sha256)
}

// RawContent is the content column as stored (a JSON reference for S3 pastes).
func (p *Paste) RawContent() string { return Deref(p.Content) }

// Content returns the paste's text. With withCache, reads are counted in Redis and pastes read more than ten times
// in 30 minutes are served from the cache; S3 pastes are fetched from MinIO.
// When S3 can't be read, it returns "" for display; code that writes the content back uses ContentErr instead.
func (s *Store) Content(p *Paste, withCache bool) string {
	c, _ := s.ContentErr(p, withCache)
	return c
}

// ContentErr is Content with the S3 read error, so that a failed read is never saved as the paste's new, empty text.
func (s *Store) ContentErr(p *Paste, withCache bool) (string, error) {
	if withCache && s.Cache != nil {
		s.Cache.IncreaseAccessCount(p)
		if s.Cache.AccessCount(p) > 10 {
			// A failed S3 read isn't cached as empty text
			if c, err := s.ContentErr(p, false); err == nil {
				s.Cache.SetContent(p, c)
			}
		}
		if c, ok := s.Cache.Content(p); ok {
			return c, nil
		}
	}
	if s.Objects != nil && p.GetStorageType() == StorageS3 {
		if p.cachedContents == nil {
			c, err := s.Objects.Fetch(p)
			if err != nil {
				log.Printf("reading paste %s from S3 failed: %v", p.Key, err)
				return "", err
			}
			p.cachedContents = &c
		}
		return *p.cachedContents, nil
	}
	return Deref(p.Content), nil
}

// SavePaste inserts or updates a paste: the version goes up, timestamps are set, the search index and the
// content cache are updated, and long contents move to S3 when MinIO is configured.
func (s *Store) SavePaste(p *Paste) error {
	if p.Version == nil {
		p.Version = Ptr(1)
	}
	*p.Version++
	p.IndexedInElastic = Ptr(false)
	now := Now()
	isNew := p.ID == 0
	if p.CreatedAt == nil {
		p.CreatedAt = &now
	} else if s.Cache != nil {
		s.Cache.Delete(p)
	}
	p.UpdatedAt = &now
	var err error
	if isNew {
		err = s.DB.Insert("pastes", p)
	} else {
		err = s.DB.Update("pastes", p)
	}
	if err != nil {
		return err
	}
	content := Deref(p.Content)
	bigEnough := p.Content != nil && utf8.RuneCountInString(content) > s.MinioThreshold
	if s.Objects != nil && p.GetType() != PasteTypeFile && (p.GetStorageType() == StorageS3 || bigEnough) {
		cp := *p
		s.Async(func() { s.storeInObjects(&cp) })
	}
	if s.Search != nil {
		cp := *p
		s.Async(func() { s.Search.StorePaste(&cp) })
	}
	return nil
}

// UpdatePasteRow writes the paste's columns without the side effects of SavePaste (version, timestamps, index).
func (s *Store) UpdatePasteRow(p *Paste) error { return s.DB.Update("pastes", p) }

// storeInObjects uploads the saved content of p (a copy taken when it was saved) and points the row at it.
//
// Uploads of one paste run one at a time, and an upload for a version that has since been saved again is skipped:
// two quick saves used to upload in parallel, and when the older upload finished last it put the older text back
// in S3 and in the row. The row is only pointed at the upload while it still has the version that was uploaded.
// When an S3 paste is saved without new text, its text is read from S3 first; if that read fails, nothing is
// uploaded, so a failed read can't replace the text with nothing.
func (s *Store) storeInObjects(p *Paste) {
	mu, _ := s.objectLocks.LoadOrStore(p.ID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	var current int
	if err := s.DB.Get(&current, "SELECT `version` FROM `pastefy_pastes` WHERE `id` = ?", p.ID); err != nil {
		return // the paste was deleted
	}
	if current != Deref(p.Version) {
		return // a newer save uploads its own text
	}
	content, err := s.ContentErr(p, false)
	if err != nil {
		log.Printf("paste %s kept its stored text: reading it from S3 failed", p.Key)
		return
	}
	ref, err := s.Objects.Store(p, content)
	if err != nil {
		log.Printf("storing paste %s in S3 failed: %v", p.Key, err)
		return
	}
	if _, err := s.DB.Exec("UPDATE `pastefy_pastes` SET `content` = ?, `storage_type` = ? WHERE `id` = ? AND `version` = ?",
		ref, StorageS3, p.ID, current); err != nil {
		log.Printf("saving the S3 reference of paste %s failed: %v", p.Key, err)
	}
}

// DeletePaste removes a paste with its comments, tags, engagement, AI info, pending jobs and uploaded file.
func (s *Store) DeletePaste(p *Paste) error {
	db := s.DB
	db.Exec("DELETE FROM `pastefy_paste_comments` WHERE `paste` = ?", p.Key)
	// Keep each tag's paste count right now that this paste no longer has it
	for _, tag := range s.RemoveAllTags(p) {
		s.UpdateTagCount(tag)
	}
	db.Exec("DELETE FROM `pastefy_public_paste_engagements` WHERE `paste_id` = ?", p.ID)
	db.Exec("DELETE FROM `pastefy_paste_ai_info` WHERE `paste_id` = ?", p.ID)
	db.Exec("DELETE FROM `pastefy_background_jobs` WHERE `type` = ? AND `entity_id` = ?", JobTypePasteAIInfo, p.ID)
	if p.GetStorageType() == StorageS3 && s.Objects != nil {
		cp := *p
		s.Async(func() {
			if err := s.Objects.Delete(&cp); err != nil {
				log.Printf("deleting paste %s from S3 failed: %v", cp.Key, err)
			}
		})
	}
	if p.IsFile() {
		if f := s.PasteFileFor(p.Key); f != nil {
			if s.Files != nil {
				s.Files.Delete(Deref(f.StoragePath))
			}
			db.Exec("DELETE FROM `pastefy_paste_files` WHERE `id` = ?", f.ID)
		}
	}
	// Always, not only when marked indexed: a failed reindex leaves the flag false while an old copy is searchable
	if s.Search != nil {
		cp := *p
		s.Async(func() { s.Search.DeletePaste(&cp) })
	}
	_, err := db.Exec("DELETE FROM `pastefy_pastes` WHERE `id` = ?", p.ID)
	if s.Cache != nil {
		s.Cache.Delete(p)
	}
	return err
}

// Tags returns the paste's tags.
func (s *Store) Tags(p *Paste) []string {
	tags := []string{}
	if err := s.DB.Select(&tags, "SELECT `tag` FROM `pastefy_paste_tags` WHERE `paste` = ? AND `tag` IS NOT NULL ORDER BY `id`", p.Key); err != nil {
		log.Printf("tag query failed: %v", err)
	}
	return tags
}

// AddTag adds a tag (cut to 30 characters), updates the tag's count and the search index.
func (s *Store) AddTag(p *Paste, tag string) {
	tag = cutTag(tag)
	s.DB.Insert("paste_tags", &PasteTag{Paste: Ptr(p.Key), Tag: Ptr(tag)})
	s.UpdateTagCount(tag)
	if s.Search != nil {
		cp := *p
		s.Async(func() { s.Search.UpdateTags(&cp) })
	}
}

// RemoveAllTags deletes every tag of the paste and returns the removed tags.
func (s *Store) RemoveAllTags(p *Paste) []string {
	old := s.Tags(p)
	s.DB.Exec("DELETE FROM `pastefy_paste_tags` WHERE `paste` = ?", p.Key)
	return old
}

func cutTag(tag string) string {
	if utf8.RuneCountInString(tag) > 30 {
		return string([]rune(tag)[:30])
	}
	return tag
}

// StarCount returns how many users starred the paste.
func (s *Store) StarCount(p *Paste) int {
	return s.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_stars` WHERE `paste` = ?", p.Key)
}

// EngagementScore returns the paste's public engagement score.
func (s *Store) EngagementScore(p *Paste) int {
	var score *int
	if err := s.DB.Get(&score, "SELECT `score` FROM `pastefy_public_paste_engagements` WHERE `paste_id` = ? LIMIT 1", p.ID); err != nil {
		return 0
	}
	return Deref(score)
}

// interestMu makes AddInterest's read-then-write one step, so concurrent stars and views (run on the async workers)
// neither lose updates nor create a second engagement row for a paste.
var interestMu sync.Mutex

// AddInterest adds to a paste's engagement score (stars, views), updates the search index and may queue an AI
// summary.
func (s *Store) AddInterest(p *Paste, score int) {
	interestMu.Lock()
	var e PublicPasteEngagement
	err := s.DB.Get(&e, "SELECT * FROM `pastefy_public_paste_engagements` WHERE `paste_id` = ? LIMIT 1", p.ID)
	now := Now()
	if err != nil {
		e = PublicPasteEngagement{PasteID: Ptr(p.ID), Score: Ptr(score), CreatedAt: now, UpdatedAt: now}
		s.DB.Insert("public_paste_engagements", &e)
	} else {
		e.Score = Ptr(Deref(e.Score) + score)
		e.UpdatedAt = now
		s.DB.Update("public_paste_engagements", &e)
	}
	interestMu.Unlock()
	if s.Search != nil {
		s.Search.UpdateEngagement(p)
	}
	if s.AI != nil {
		s.AI.EnqueueIfEligible(p)
	}
}

// MultiPasteParts decodes the parts of a MULTI_PASTE (a JSON array of {name, contents}).
func (s *Store) MultiPasteParts(p *Paste) []map[string]any {
	var parts []map[string]any
	_ = json.Unmarshal([]byte(s.Content(p, true)), &parts)
	return parts
}

// PasteFileFor returns the uploaded file of a FILE paste, or nil.
func (s *Store) PasteFileFor(pasteKey string) *PasteFile {
	var f PasteFile
	if err := s.DB.Get(&f, "SELECT * FROM `pastefy_paste_files` WHERE `paste` = ? LIMIT 1", pasteKey); err != nil {
		return nil
	}
	return &f
}

// AIInfo returns the stored AI summary of a paste, or nil.
func (s *Store) AIInfo(p *Paste) *PasteAIInfo {
	var a PasteAIInfo
	if err := s.DB.Get(&a, "SELECT * FROM `pastefy_paste_ai_info` WHERE `paste_id` = ? LIMIT 1", p.ID); err != nil {
		return nil
	}
	return &a
}

// DeleteExpiredPastes removes every paste whose expiry time has passed.
func (s *Store) DeleteExpiredPastes() {
	for _, p := range s.Pastes("WHERE `expire_at` IS NOT NULL AND `expire_at` < ?", Now()) {
		if err := s.DeletePaste(p); err != nil {
			log.Printf("deleting expired paste %s failed: %v", p.Key, err)
		}
	}
}
