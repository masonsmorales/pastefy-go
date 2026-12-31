package api

import (
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// createFolderRequest is the body of POST /api/v2/folder.
type createFolderRequest struct {
	Name   *string `json:"name"`   // required
	Parent *string `json:"parent"` // key of one of the user's folders, optional
}

// createFolderResponse is POST /api/v2/folder.
type createFolderResponse struct {
	Success bool        `json:"success"`
	Folder  *jsonFolder `json:"folder,omitempty"`
}

// createFolder is POST /api/v2/folder: makes a folder, inside parent when that is one of the user's folders.
func (h *handlers) createFolder(c *httpx.Ctx) (any, error) {
	if err := permit(c, "folders:create"); err != nil {
		return nil, err
	}
	var req createFolderRequest
	if err := c.Bind(&req); err != nil {
		return nil, err
	}
	if req.Name == nil || *req.Name == "" {
		return nil, httpx.Validation("name is required")
	}
	a, u := h.a, c.User
	f := store.NewFolder()
	f.UserID = &u.ID
	f.Name = req.Name
	// A parent that doesn't exist or belongs to someone else is ignored, as before
	if req.Parent != nil {
		if parent := a.Store.FolderByKey(*req.Parent); parent != nil && store.Deref(parent.UserID) == u.ID {
			f.Parent = parent.Key
		}
	}
	if err := a.Store.SaveFolder(f); err != nil {
		return nil, err
	}
	return &createFolderResponse{Success: true, Folder: wrapFolder(resp.NewFolder(a, f, true, true, true, false))}, nil
}

// folders is GET /api/v2/folder: a page of folders, newest first. Users see their own; admins see everyone's
// (user_id narrows it to one user); signed-out requests need PASTEFY_LIST_PASTES=true.
func (h *handlers) folders(c *httpx.Ctx) (any, error) {
	if err := permit(c, "folders:read"); err != nil {
		return nil, err
	}
	q := store.FoldersTable.NewQuery()
	if err := h.userIDFilter(c, q, "folder"); err != nil {
		return nil, err
	}
	limit, offset, err := h.pagination(c)
	if err != nil {
		return nil, err
	}
	q.Search(c.Query("search"))
	applyQueryFilter(q, folderFilters, c.QueryValues())
	if err := q.Order("createdAt", true); err != nil {
		return nil, err
	}
	clause, args := q.Clause()
	var rows []*store.Folder
	if err := h.a.DB.Select(&rows, "SELECT * FROM `pastefy_folder`"+clause+" LIMIT ? OFFSET ?", append(args, limit, offset)...); err != nil {
		return nil, err
	}
	out := make([]*jsonFolder, 0, len(rows))
	for _, f := range rows {
		out = append(out, wrapFolder(resp.NewFolder(h.a, f, false, false, false, false)))
	}
	return out, nil
}

// folder is GET /api/v2/folder/{id}: the folder with its sub-folders (hide_children leaves out their children)
// and pastes. Private pastes are shown only to the folder's owner, and Unlisted ones only to the owner and admins:
// anyone else sees only the Public pastes in it.
func (h *handlers) folder(c *httpx.Ctx) (any, error) {
	if err := permit(c, "folders:read"); err != nil {
		return nil, err
	}
	f := h.a.Store.FolderByKey(c.Param("id"))
	if f == nil {
		return nil, httpx.NotFound()
	}
	owner := c.User != nil && c.User.ID == store.Deref(f.UserID)
	return wrapFolder(resp.NewFolderFor(h.a, f, true, !c.QueryHas("hide_children"), true, owner, owner || c.User.IsAdmin())), nil
}

// deleteFolder is DELETE /api/v2/folder/{id}: the owner or an admin removes the folder with its sub-folders and
// every paste in them. The Java server kept private pastes and left them pointing at the removed folder; all
// pastes are removed now. Anyone else gets {"success": false}.
// folderDeleteSummary is GET /api/v2/folder/{id}/delete-summary: the counts for the delete confirmation (the
// owner's pastes that would be deleted, other people's pastes that would be taken out and kept, and subfolders). Only
// the folder's owner and admins can see it; it has no paste content.
func (h *handlers) folderDeleteSummary(c *httpx.Ctx) (any, error) {
	if err := permit(c, "folders:read"); err != nil {
		return nil, err
	}
	f := h.a.Store.FolderByKey(c.Param("id"))
	if f == nil {
		return nil, httpx.NotFound()
	}
	if store.Deref(f.UserID) != c.User.ID && !c.User.IsAdmin() {
		return nil, httpx.PermissionsDenied()
	}
	return h.a.Store.FolderDeleteSummary(f), nil
}

func (h *handlers) deleteFolder(c *httpx.Ctx) (any, error) {
	if err := permit(c, "folders:delete"); err != nil {
		return nil, err
	}
	f := h.a.Store.FolderByKey(c.Param("id"))
	if f == nil {
		return nil, httpx.NotFound()
	}
	r := httpx.ActionResponse{}
	if store.Deref(f.UserID) == c.User.ID || c.User.IsAdmin() {
		if err := h.a.Store.DeleteFolder(f); err != nil {
			return nil, err
		}
		r.Success = true
	}
	return r, nil
}
