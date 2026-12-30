package elastic

import (
	"log"
	"strconv"

	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Index keeps the pastes index up to date (store.SearchIndex).
type Index struct {
	C     *Client
	Store *store.Store
}

// StorePaste indexes the whole paste and marks it as indexed in the database.
func (x *Index) StorePaste(p *store.Paste) {
	if err := x.storeDoc(p); err != nil {
		log.Printf("ELASTIC: indexing paste %d failed: %v", p.ID, err)
		return
	}
	if _, err := x.Store.DB.Exec("UPDATE `pastefy_pastes` SET `indexed_in_elastic` = ? WHERE `id` = ?", true, p.ID); err != nil {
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

// DeletePaste removes the paste from the index.
func (x *Index) DeletePaste(p *store.Paste) {
	ctx, cancel := timeout()
	defer cancel()
	es := x.C.es
	if _, err := do(es.Delete(PastesIndex, strconv.Itoa(p.ID), es.Delete.WithContext(ctx))); err != nil {
		log.Printf("ELASTIC: removing paste %d failed: %v", p.ID, err)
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
