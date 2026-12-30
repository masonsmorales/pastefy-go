package store

import "log"

// TagByName returns the tag listing, or nil.
func (s *Store) TagByName(tag string) *TagListing {
	var t TagListing
	if err := s.DB.Get(&t, "SELECT * FROM `pastefy_tag_listing` WHERE `tag` = ? LIMIT 1", cutTag(tag)); err != nil {
		return nil
	}
	return &t
}

// SaveTag inserts or updates a tag listing.
func (s *Store) SaveTag(t *TagListing) error {
	if s.TagByName(t.Tag) == nil {
		return s.DB.Insert("tag_listing", t)
	}
	return s.DB.Update("tag_listing", t)
}

// TagOrCreate returns the tag listing, creating it when needed. With AI on, a description is written in the
// background for new tags.
func (s *Store) TagOrCreate(tag string) *TagListing {
	tag = cutTag(tag)
	if t := s.TagByName(tag); t != nil {
		return t
	}
	t := &TagListing{Tag: tag, PasteCount: Ptr(0)}
	if err := s.DB.Insert("tag_listing", t); err != nil {
		log.Printf("creating tag %q failed: %v", tag, err)
	}
	if s.AI != nil {
		go func() {
			desc, err := s.AI.GenerateTagDescription(t)
			if err != nil || desc == "" {
				return
			}
			t.Description = &desc
			s.DB.Update("tag_listing", t)
		}()
	}
	return t
}

// UpdateTagCount recounts the pastes with the tag.
func (s *Store) UpdateTagCount(tag string) {
	t := s.TagOrCreate(tag)
	t.PasteCount = Ptr(s.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_tags` WHERE `tag` = ?", t.Tag))
	s.DB.Update("tag_listing", t)
}
