package elastic

import (
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Index keeps the pastes index up to date (store.SearchIndex).
type Index struct {
	C     *Client
	Store *store.Store
}

// StorePaste indexes the whole paste. Only a successful index marks it as indexed, and only while it's still the
// version that was indexed, so a failed or out-of-date index is left for RetryPending.
func (x *Index) StorePaste(p *store.Paste) {
	if err := x.storeDoc(p); err != nil {
		log.Printf("ELASTIC: indexing paste %d failed, will retry: %v", p.ID, err)
		return
	}
	q, args := "UPDATE `pastefy_pastes` SET `indexed_in_elastic` = ? WHERE `id` = ?", []any{true, p.ID}
	if p.Version != nil {
		q, args = q+" AND `version` = ?", append(args, *p.Version)
	}
	if _, err := x.Store.DB.Exec(q, args...); err != nil {
		log.Printf("ELASTIC: marking paste %d as indexed failed: %v", p.ID, err)
	}
	log.Printf("Storing to elastic done %d", p.ID)
}

func (x *Index) storeDoc(p *store.Paste) error {
	ctx, cancel := timeout()
	defer cancel()
	es := x.C.es
	_, err := do(es.Index(PastesIndex, jsonBody(NewDoc(x.Store, p)), es.Index.WithContext(ctx),
		es.Index.WithDocumentID(strconv.Itoa(p.ID))))
	return err
}

// DeletePaste removes the paste from the index. A failure is kept in pastefy_elastic_pending_deletes and retried,
// since the paste row is gone by then.
func (x *Index) DeletePaste(p *store.Paste) {
	if x.removeFromIndex(p.ID) {
		return
	}
	now := store.Now()
	if _, err := x.Store.DB.Exec("INSERT INTO `pastefy_elastic_pending_deletes` (`paste_id`, `created_at`, `updated_at`) VALUES (?, ?, ?)",
		p.ID, now, now); err != nil {
		log.Printf("ELASTIC: keeping paste %d for a later removal failed: %v", p.ID, err)
	}
}

func (x *Index) removeFromIndex(id int) bool {
	ctx, cancel := timeout()
	defer cancel()
	es := x.C.es
	_, err := do(es.Delete(PastesIndex, strconv.Itoa(id), es.Delete.WithContext(ctx)))
	var se *StatusError
	if err == nil || (errors.As(err, &se) && se.Status == 404) {
		return true // not in the index is what a delete wants
	}
	log.Printf("ELASTIC: removing paste %d failed, will retry: %v", id, err)
	return false
}

// RetryPending runs every minute: it retries failed removals, then indexes pastes that changed but aren't marked
// indexed (a failed index, or one still waiting). Pastes changed in the last minute are left to their own index call.
func (x *Index) RetryPending() {
	var pending []struct {
		ID      int `db:"id"`
		PasteID int `db:"paste_id"`
	}
	if err := x.Store.DB.Select(&pending, "SELECT `id`, `paste_id` FROM `pastefy_elastic_pending_deletes` ORDER BY `id` LIMIT 500"); err != nil {
		log.Printf("ELASTIC: reading pending removals failed: %v", err)
	}
	for _, d := range pending {
		if x.removeFromIndex(d.PasteID) {
			x.Store.DB.Exec("DELETE FROM `pastefy_elastic_pending_deletes` WHERE `id` = ?", d.ID)
		}
	}
	cutoff := store.Now().Add(-time.Minute)
	for _, p := range x.Store.Pastes("WHERE (`indexed_in_elastic` = ? OR `indexed_in_elastic` IS NULL) AND `updated_at` < ? ORDER BY `id` LIMIT 200", false, cutoff) {
		x.StorePaste(p)
	}
}

// scriptByID runs an update script on the document whose "id" field is the paste's id.
func (x *Index) scriptByID(p *store.Paste, source string, params map[string]any) error {
	ctx, cancel := timeout()
	defer cancel()
	es := x.C.es
	body := map[string]any{
		"query":  map[string]any{"term": map[string]any{"id": map[string]any{"value": strconv.Itoa(p.ID)}}},
		"script": map[string]any{"source": source, "params": params},
	}
	_, err := do(es.UpdateByQuery([]string{PastesIndex}, es.UpdateByQuery.WithContext(ctx), es.UpdateByQuery.WithBody(jsonBody(body))))
	return err
}

// UpdateTags writes the paste's current tags into its document.
//
// The Java server passed the tags under the parameter name "engagementScore" while its script read params.tags,
// which cleared the tags in the index; this sends them as "tags" so tag filters keep working.
func (x *Index) UpdateTags(p *store.Paste) {
	if err := x.scriptByID(p, "ctx._source.tags = params.tags", map[string]any{"tags": x.Store.Tags(p)}); err != nil {
		log.Printf("ELASTIC: updating the tags of paste %d failed: %v", p.ID, err)
	}
}

// UpdateEngagement writes the paste's current engagement score into its document.
func (x *Index) UpdateEngagement(p *store.Paste) {
	err := x.scriptByID(p, "ctx._source.engagementScore = params.engagementScore",
		map[string]any{"engagementScore": x.Store.EngagementScore(p)})
	if err != nil {
		log.Printf("ELASTIC: updating the engagement of paste %d failed: %v", p.ID, err)
	}
}

const (
	addStarScript = "ctx._source.starCount = params.starCount; if (ctx._source.starredBy == null) { ctx._source.starredBy = []; } ctx._source.starredBy.add(params.userId);"
	// removeStarScript is the Java server's script, concatenated exactly as it sent it.
	removeStarScript = "if (ctx._source.starredBy != null) { " +
		"int idx = ctx._source.starredBy.indexOf(params.userId);" +
		"if (idx != -1) {" +
		"    ctx._source.starredBy.remove(idx);" +
		"}" +
		"} " +
		"ctx._source.starCount = params.starCount;"
)

func (x *Index) updateStar(p *store.Paste, u *store.User, script string) error {
	ctx, cancel := timeout()
	defer cancel()
	es := x.C.es
	body := map[string]any{"script": map[string]any{
		"source": script,
		"params": map[string]any{"userId": u.ID, "starCount": x.Store.StarCount(p)},
	}}
	_, err := do(es.Update(PastesIndex, strconv.Itoa(p.ID), jsonBody(body), es.Update.WithContext(ctx)))
	return err
}

// AddStar records a new star in the paste's document.
func (x *Index) AddStar(p *store.Paste, u *store.User) {
	if err := x.updateStar(p, u, addStarScript); err != nil {
		log.Printf("ELASTIC: adding a star to paste %d failed: %v", p.ID, err)
	}
}

// RemoveStar removes a star from the paste's document.
func (x *Index) RemoveStar(p *store.Paste, u *store.User) {
	if err := x.updateStar(p, u, removeStarScript); err != nil {
		log.Printf("ELASTIC: removing a star from paste %d failed: %v", p.ID, err)
	}
}
