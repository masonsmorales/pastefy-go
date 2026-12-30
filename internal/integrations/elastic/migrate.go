package elastic

import "fmt"

func keyword() map[string]any { return map[string]any{"type": "keyword"} }

func typed(t string) map[string]any { return map[string]any{"type": t} }

// textWithKeyword is a text field with a "keyword" sub-field for exact matches and sorting.
func textWithKeyword() map[string]any {
	return map[string]any{"type": "text", "fields": map[string]any{"keyword": keyword()}}
}

// PasteMapping returns the field mapping of the pastes index (the Java ElasticMigrator's builders).
func PasteMapping() map[string]any {
	return map[string]any{
		"key":     keyword(),
		"title":   textWithKeyword(),
		"content": typed("text"),

		"version":         typed("integer"),
		"starCount":       typed("integer"),
		"engagementScore": typed("integer"),

		"userId":      keyword(),
		"forkedFrom":  keyword(),
		"visibility":  keyword(),
		"folder":      keyword(),
		"type":        keyword(),
		"storageType": keyword(),

		"tags":      keyword(),
		"starredBy": keyword(),

		"encrypted": typed("boolean"),

		"expireAt":  typed("date"),
		"createdAt": typed("date"),
		"updatedAt": typed("date"),

		"user": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":           keyword(),
				"type":         keyword(),
				"authId":       keyword(),
				"authProvider": keyword(),
				"avatar":       typed("text"),
				"name":         textWithKeyword(),
				"uniqueName":   textWithKeyword(),
				"eMail":        textWithKeyword(),
				"createdAt":    typed("date"),
				"updatedAt":    typed("date"),
			},
		},
	}
}

// Migrate creates the pastes index with its mapping, or updates the mapping of an existing index.
func (c *Client) Migrate() error {
	ctx, cancel := timeout()
	defer cancel()
	props := PasteMapping()
	if !c.IndexAvailable(PastesIndex) {
		_, err := do(c.es.Indices.Create(PastesIndex, c.es.Indices.Create.WithContext(ctx),
			c.es.Indices.Create.WithBody(jsonBody(map[string]any{"mappings": map[string]any{"properties": props}}))))
		if err != nil {
			return fmt.Errorf("creating index %s: %w", PastesIndex, err)
		}
		c.available[PastesIndex] = true
		return nil
	}
	_, err := do(c.es.Indices.PutMapping([]string{PastesIndex}, jsonBody(map[string]any{"properties": props}),
		c.es.Indices.PutMapping.WithContext(ctx)))
	if err != nil {
		return fmt.Errorf("updating the mapping of %s: %w", PastesIndex, err)
	}
	return nil
}
