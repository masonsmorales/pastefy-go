package api

import "github.com/masonsmorales/pastefy-go/internal/resp"

// The shared resp.Paste and resp.Folder tag their lists with omitempty, so an empty list is left out. The Java
// server wrote empty lists as [] ("tags": [] on every existing paste, "children": [] and "pastes": [] on folders
// whose contents were fetched). These wrappers restore that for this package's responses.

// jsonPaste is a paste response whose "tags" is always written for an existing paste.
type jsonPaste struct {
	*resp.Paste
	Tags *[]string `json:"tags,omitempty"` // shadows resp.Paste.Tags
}

func wrapPaste(p *resp.Paste) *jsonPaste {
	out := &jsonPaste{Paste: p}
	if p.Exists {
		tags := p.Tags
		if tags == nil {
			tags = []string{}
		}
		out.Tags = &tags
	}
	return out
}

func wrapPastes(list []*resp.Paste) []*jsonPaste {
	out := make([]*jsonPaste, 0, len(list))
	for _, p := range list {
		out = append(out, wrapPaste(p))
	}
	return out
}

// jsonFolder is a folder response whose fetched lists are written even when empty.
type jsonFolder struct {
	Exists   bool           `json:"exists"`
	ID       *string        `json:"id,omitempty"`
	Name     *string        `json:"name,omitempty"`
	UserID   *string        `json:"user_id,omitempty"`
	Children *[]*jsonFolder `json:"children,omitempty"`
	Pastes   *[]*jsonPaste  `json:"pastes,omitempty"`
	Created  *string        `json:"created,omitempty"`
}

// wrapFolder converts a folder response; resp.NewFolder leaves a list nil only when it wasn't fetched.
func wrapFolder(f *resp.Folder) *jsonFolder {
	out := &jsonFolder{Exists: f.Exists, ID: f.ID, Name: f.Name, UserID: f.UserID, Created: f.Created}
	if f.Children != nil {
		children := wrapFolders(f.Children)
		out.Children = &children
	}
	if f.Pastes != nil {
		pastes := wrapPastes(f.Pastes)
		out.Pastes = &pastes
	}
	return out
}

func wrapFolders(list []*resp.Folder) []*jsonFolder {
	out := make([]*jsonFolder, 0, len(list))
	for _, f := range list {
		out = append(out, wrapFolder(f))
	}
	return out
}
