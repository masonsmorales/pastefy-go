package store

import "log"

// NewFolder returns an unsaved folder with a random 8-character key.
func NewFolder() *Folder {
	return &Folder{Key: Ptr(RandomString(8)), Name: Ptr("")}
}

// FolderByKey returns the folder, or nil.
func (s *Store) FolderByKey(key string) *Folder {
	var f Folder
	if err := s.DB.Get(&f, "SELECT * FROM `pastefy_folder` WHERE `key` = ? LIMIT 1", key); err != nil {
		return nil
	}
	return &f
}

// Folders runs a query on pastefy_folder; where starts with "WHERE" or "ORDER" or is empty.
func (s *Store) Folders(where string, args ...any) []*Folder {
	var out []*Folder
	if err := s.DB.Select(&out, "SELECT * FROM `pastefy_folder` "+where, args...); err != nil {
		log.Printf("folder query failed: %v", err)
	}
	return out
}

// SaveFolder inserts a new folder (ID 0) or updates an existing one, setting the timestamps.
func (s *Store) SaveFolder(f *Folder) error {
	now := Now()
	f.UpdatedAt = now
	if f.ID == 0 {
		f.CreatedAt = now
		return s.DB.Insert("folder", f)
	}
	return s.DB.Update("folder", f)
}

// FolderPastes returns the folder's pastes, newest change first. Private pastes are left out unless showPrivate.
func (s *Store) FolderPastes(f *Folder, showPrivate bool) []*Paste {
	return s.FolderPastesFor(f, showPrivate, true)
}

// FolderPastesFor is FolderPastes with showUnlisted: when false (visitors other than the folder's owner and admins)
// only Public pastes are listed, since an Unlisted paste is only for people who have its link.
func (s *Store) FolderPastesFor(f *Folder, showPrivate, showUnlisted bool) []*Paste {
	if !showUnlisted {
		return s.Pastes("WHERE `folder` = ? AND `visibility` = ? ORDER BY `updated_at` DESC", Deref(f.Key), VisibilityPublic)
	}
	if showPrivate {
		// An admin can file someone else's paste here; its private pastes stay hidden from the folder's owner
		return s.Pastes("WHERE `folder` = ? AND (`visibility` IS NULL OR `visibility` != ? OR `user_id` = ?) ORDER BY `updated_at` DESC",
			Deref(f.Key), VisibilityPrivate, Deref(f.UserID))
	}
	return s.Pastes("WHERE `folder` = ? AND (`visibility` IS NULL OR `visibility` != ?) ORDER BY `updated_at` DESC", Deref(f.Key), VisibilityPrivate)
}

// ChildFolders returns the folder's direct children, newest change first.
func (s *Store) ChildFolders(f *Folder) []*Folder {
	return s.Folders("WHERE `parent` = ? ORDER BY `updated_at` DESC", Deref(f.Key))
}

// RootFolders returns a user's top-level folders.
func (s *Store) RootFolders(userID string) []*Folder {
	return s.Folders("WHERE `user_id` = ? AND `parent` IS NULL", userID)
}

// FolderDeleteSummary is what DeleteFolder would do, counted over the folder and its subfolders.
type FolderDeleteSummary struct {
	DeletedPastes int `json:"deleted_pastes"`
	KeptPastes    int `json:"kept_pastes"`
	Subfolders    int `json:"subfolders"`
}

// FolderDeleteSummary counts, over the folder and its subfolders, the folder owners' pastes DeleteFolder would delete
// (private ones included), other people's pastes it would take out and keep, and the subfolders.
func (s *Store) FolderDeleteSummary(f *Folder) *FolderDeleteSummary {
	sum := &FolderDeleteSummary{}
	s.addToDeleteSummary(f, sum)
	return sum
}

func (s *Store) addToDeleteSummary(f *Folder, sum *FolderDeleteSummary) {
	for _, p := range s.Pastes("WHERE `folder` = ?", Deref(f.Key)) {
		if f.UserID != nil && Deref(p.UserID) == *f.UserID {
			sum.DeletedPastes++
		} else {
			sum.KeptPastes++
		}
	}
	for _, child := range s.ChildFolders(f) {
		sum.Subfolders++
		s.addToDeleteSummary(child, sum)
	}
}

// DeleteFolder removes the folder and its sub-folders. The folder owner's pastes in it are deleted, whatever their
// visibility; other users' pastes (filed there by an admin) are kept and taken out of the folder.
func (s *Store) DeleteFolder(f *Folder) error {
	for _, p := range s.Pastes("WHERE `folder` = ?", Deref(f.Key)) {
		if f.UserID != nil && Deref(p.UserID) == *f.UserID {
			s.DeletePaste(p)
			continue
		}
		p.Folder = nil
		if err := s.SavePaste(p); err != nil {
			log.Printf("taking paste %s out of folder %s failed: %v", p.Key, Deref(f.Key), err)
		}
	}
	for _, child := range s.ChildFolders(f) {
		s.DeleteFolder(child)
	}
	_, err := s.DB.Exec("DELETE FROM `pastefy_folder` WHERE `id` = ?", f.ID)
	return err
}
