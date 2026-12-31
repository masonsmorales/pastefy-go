// Package elastic mirrors pastes in Elasticsearch and runs paste lists there when ELASTICSEARCH_URL is set. It is a
// port of the Java server's ElasticPaste, ElasticStars, ElasticMigrator and the Elasticsearch half of
// ListQueryTransformer/PasteQueryBuilder.
package elastic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	elasticsearch "github.com/elastic/go-elasticsearch/v9"
	"github.com/elastic/go-elasticsearch/v9/esapi"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

// PastesIndex is the index that holds the pastes (the Java server's INDEXES list has only this one).
const PastesIndex = "pastefy_pastes"

// Client talks to Elasticsearch.
type Client struct {
	es *elasticsearch.Client
	// available lists the indexes that existed when the server started (the Java server's availableIndexes).
	available map[string]bool
}

// New connects with the ELASTICSEARCH_* settings and checks which indexes exist. It returns nil when
// ELASTICSEARCH_URL isn't set.
func New(cfg *config.Config) (*Client, error) {
	url, ok := cfg.Lookup("elasticsearch.url")
	if !ok {
		return nil, nil
	}
	ec := elasticsearch.Config{Addresses: []string{url}}
	if cfg.Has("elasticsearch.user") && cfg.Has("elasticsearch.password") {
		log.Println("ELASTIC: Using username and password for authentication")
		ec.Username = cfg.Get("elasticsearch.user", "elastic")
		ec.Password = cfg.Get("elasticsearch.password", "changeme")
	} else {
		log.Println("ELASTIC: Using API key for authentication")
		ec.APIKey = cfg.Get("elasticsearch.apikey", "elastic")
	}
	es, err := elasticsearch.NewClient(ec)
	if err != nil {
		return nil, err
	}
	c := &Client{es: es, available: map[string]bool{}}
	c.checkIndexes()
	return c, nil
}

// checkIndexes records which indexes exist.
func (c *Client) checkIndexes() {
	for _, index := range []string{PastesIndex} {
		res, err := c.es.Indices.Exists([]string{index})
		if err != nil {
			log.Printf("ELASTIC: Index %s does not exist", index)
			continue
		}
		res.Body.Close()
		if res.StatusCode == http.StatusOK {
			c.available[index] = true
		}
	}
}

// IndexAvailable reports whether the index existed when the server started.
func (c *Client) IndexAvailable(index string) bool { return c.available[index] }

// do runs a request and returns the body of a successful answer; Elasticsearch errors become Go errors.
func do(res *esapi.Response, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.IsError() {
		return nil, &StatusError{Status: res.StatusCode, Body: truncate(string(body), 500)}
	}
	return body, nil
}

// StatusError is an error answer from Elasticsearch.
type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("elasticsearch answered %d: %s", e.Status, e.Body)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

func timeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// Count returns how many documents the pastes index holds (the /api/v2/app/stats "indexed_pastes" value).
func (c *Client) Count() (int64, error) {
	ctx, cancel := timeout()
	defer cancel()
	body, err := do(c.es.Count(c.es.Count.WithContext(ctx), c.es.Count.WithIndex(PastesIndex)))
	if err != nil {
		return 0, err
	}
	var r struct {
		Count int64 `json:"count"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, err
	}
	return r.Count, nil
}

// Recheck looks again which indexes exist (used before a migration started from the command line).
func (c *Client) Recheck() *Client {
	c.available = map[string]bool{}
	c.checkIndexes()
	return c
}
