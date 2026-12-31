package elastic

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/store"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

// Millis is a time written as epoch milliseconds, as the Java client wrote java.sql.Timestamp values.
type Millis struct{ time.Time }

// MarshalJSON writes epoch milliseconds.
func (m Millis) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatInt(m.UnixMilli(), 10)), nil
}

// UnmarshalJSON reads epoch milliseconds, or an ISO-8601 or "yyyy-MM-dd HH:mm:ss" string.
func (m *Millis) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		m.Time = time.UnixMilli(n)
		return nil
	}
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return err
	}
	if n, err := strconv.ParseInt(str, 10, 64); err == nil {
		m.Time = time.UnixMilli(n)
		return nil
	}
	if t, ok := timefmt.Parse(str); ok {
		m.Time = t
	}
	return nil
}

func millisPtr(t *time.Time) *Millis {
	if t == nil {
		return nil
	}
	return &Millis{*t}
}

// Doc is a paste as stored in the index (the Java ElasticPaste). Field names and the null handling (null fields are
// left out) match what the Java client wrote, so indexes built by either server work with both.
type Doc struct {
	ID              int      `json:"id"`
	Key             *string  `json:"key,omitempty"`
	Title           *string  `json:"title,omitempty"`
	Content         *string  `json:"content,omitempty"`
	UserID          *string  `json:"userId,omitempty"`
	ForkedFrom      *string  `json:"forkedFrom,omitempty"`
	Encrypted       bool     `json:"encrypted"`
	Folder          *string  `json:"folder,omitempty"`
	Type            *string  `json:"type,omitempty"`
	Visibility      *string  `json:"visibility,omitempty"`
	ExpireAt        *Millis  `json:"expireAt,omitempty"`
	CreatedAt       *Millis  `json:"createdAt,omitempty"`
	UpdatedAt       *Millis  `json:"updatedAt,omitempty"`
	StorageType     *string  `json:"storageType,omitempty"`
	Version         *int     `json:"version,omitempty"`
	EngagementScore *int     `json:"engagementScore,omitempty"`
	Tags            []string `json:"tags"`
	StarCount       *int     `json:"starCount,omitempty"`
	StarredBy       []string `json:"starredBy"`
	User            *DocUser `json:"user,omitempty"`
}

// DocUser is the paste owner inside a Doc (the Java ElasticUser). Email addresses are no longer indexed; documents
// indexed earlier still carry eMail, which is ignored when read.
type DocUser struct {
	ID           string  `json:"id,omitempty"`
	Name         *string `json:"name,omitempty"`
	UniqueName   *string `json:"uniqueName,omitempty"`
	Avatar       *string `json:"avatar,omitempty"`
	AuthID       *string `json:"authId,omitempty"`
	AuthProvider *string `json:"authProvider,omitempty"`
	Type         *string `json:"type,omitempty"`
	CreatedAt    *Millis `json:"createdAt,omitempty"`
	UpdatedAt    *Millis `json:"updatedAt,omitempty"`
}

// NewDocUser converts a user.
func NewDocUser(u *store.User) *DocUser {
	if u == nil {
		return nil
	}
	created, updated := u.CreatedAt, u.UpdatedAt
	return &DocUser{
		ID: u.ID, Name: u.Name, UniqueName: u.UniqueName, Avatar: u.Avatar, AuthID: u.AuthID,
		AuthProvider: u.AuthProvider, Type: store.Ptr(u.UserType()),
		CreatedAt: &Millis{created}, UpdatedAt: &Millis{updated},
	}
}

// NewDoc builds the index document of a paste: its content (read from S3 when stored there), tags, stars,
// engagement score and owner.
func NewDoc(s *store.Store, p *store.Paste) *Doc {
	key := p.Key
	content := s.Content(p, false)
	d := &Doc{
		ID:              p.ID,
		Key:             &key,
		Title:           p.Title,
		Content:         &content,
		UserID:          p.UserID,
		ForkedFrom:      p.ForkedFrom,
		Encrypted:       p.IsEncrypted(),
		Folder:          p.Folder,
		Type:            store.Ptr(p.GetType()),
		Visibility:      p.Visibility,
		ExpireAt:        millisPtr(p.ExpireAt),
		CreatedAt:       millisPtr(p.CreatedAt),
		UpdatedAt:       millisPtr(p.UpdatedAt),
		StorageType:     store.Ptr(p.GetStorageType()),
		Version:         p.Version,
		EngagementScore: store.Ptr(s.EngagementScore(p)),
		Tags:            s.Tags(p),
		StarCount:       store.Ptr(s.StarCount(p)),
		StarredBy:       starredBy(s, p),
	}
	if p.UserID != nil {
		d.User = NewDocUser(s.UserByID(*p.UserID))
	}
	return d
}

func starredBy(s *store.Store, p *store.Paste) []string {
	ids := []string{}
	if err := s.DB.Select(&ids, "SELECT `user_id` FROM `pastefy_paste_stars` WHERE `paste` = ? AND `user_id` IS NOT NULL ORDER BY `id`", p.Key); err != nil {
		return []string{}
	}
	return ids
}
