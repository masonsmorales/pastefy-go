// Package minio keeps paste contents in S3-compatible storage (MinIO) when MINIO_SERVER, MINIO_ACCESS_KEY and
// MINIO_SECRET_KEY are set. It is a port of the Java server's MinioPaste.
package minio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	mc "github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Ref is the JSON reference saved in the content column of an S3 paste. The field names are the Java server's, so
// pastes stored by either server can be read by both.
type Ref struct {
	Server     string  `json:"server"`
	Bucket     string  `json:"bucket"`
	ObjectName string  `json:"objectName"`
	Region     *string `json:"region"` // written as null when unknown; the Java reader expects the key
	ETag       string  `json:"etag"`
}

// Objects stores paste contents in a bucket (store.ObjectStore).
type Objects struct {
	client *mc.Client
	server string
	bucket string
	region string
}

// New connects with the MINIO_* settings. It returns nil when MinIO isn't configured.
func New(cfg *config.Config) (*Objects, error) {
	if !cfg.Has("minio.server") || !cfg.Has("minio.access.key") || !cfg.Has("minio.secret.key") {
		return nil, nil
	}
	server := cfg.Get("minio.server", "")
	host, secure, err := endpoint(server)
	if err != nil {
		return nil, err
	}
	pool := cfg.Int("minio.pool", 50)
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          pool,
		MaxIdleConnsPerHost:   pool,
		IdleConnTimeout:       2 * time.Minute,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
	}
	region := cfg.Get("minio.region", "")
	client, err := mc.New(host, &mc.Options{
		Creds:     credentials.NewStaticV4(cfg.Get("minio.access.key", ""), cfg.Get("minio.secret.key", ""), ""),
		Secure:    secure,
		Region:    region,
		Transport: transport,
	})
	if err != nil {
		return nil, err
	}
	return &Objects{client: client, server: server, bucket: cfg.Get("minio.bucket", "pastefy"), region: region}, nil
}

// endpoint splits MINIO_SERVER ("http://minio:9000", or "minio:9000", which means HTTPS) into host and TLS flag.
func endpoint(server string) (string, bool, error) {
	if !strings.Contains(server, "://") {
		return strings.TrimSuffix(server, "/"), true, nil
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return "", false, fmt.Errorf("MINIO_SERVER %q isn't a valid URL", server)
	}
	return u.Host, u.Scheme == "https", nil
}

// ObjectName returns where a paste's content is stored: pastes/<user or anonymous>/<ab>/<cd>/<key>/contents.txt,
// where ab and cd are the first four characters of the key.
func ObjectName(p *store.Paste) string {
	key := p.Key
	prefix := ""
	if len(key) >= 4 {
		prefix = key[0:2] + "/" + key[2:4] + "/"
	}
	if p.UserID != nil {
		return "pastes/" + *p.UserID + "/" + prefix + key + "/contents.txt"
	}
	return "pastes/anonymous/" + prefix + key + "/contents.txt"
}

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 60*time.Second)
}

// Store uploads the content and returns the JSON reference to save in the content column.
func (o *Objects) Store(p *store.Paste, content string) (string, error) {
	c, cancel := ctx()
	defer cancel()
	owner := "anonymous"
	if p.UserID != nil {
		owner = *p.UserID
	}
	data := []byte(content)
	info, err := o.client.PutObject(c, o.bucket, ObjectName(p), bytes.NewReader(data), int64(len(data)), mc.PutObjectOptions{
		ContentType: "text/plain",
		UserTags:    map[string]string{"userId": owner, "paste": p.Key},
	})
	if err != nil {
		return "", err
	}
	ref := Ref{Server: o.server, Bucket: info.Bucket, ObjectName: info.Key, ETag: info.ETag}
	if o.region != "" {
		ref.Region = &o.region
	}
	b, err := json.Marshal(ref)
	return string(b), err
}

// ParseRef reads the reference saved in an S3 paste's content column. A missing bucket means MINIO_BUCKET.
func (o *Objects) ParseRef(p *store.Paste) (Ref, error) {
	var ref Ref
	if err := json.Unmarshal([]byte(p.RawContent()), &ref); err != nil {
		return ref, fmt.Errorf("paste %s has no readable S3 reference: %w", p.Key, err)
	}
	if ref.Bucket == "" {
		ref.Bucket = o.bucket
	}
	if ref.ObjectName == "" {
		return ref, errors.New("paste " + p.Key + " has an S3 reference without an object name")
	}
	return ref, nil
}

// Fetch reads the content an S3 paste points to.
func (o *Objects) Fetch(p *store.Paste) (string, error) {
	ref, err := o.ParseRef(p)
	if err != nil {
		return "", err
	}
	c, cancel := ctx()
	defer cancel()
	obj, err := o.client.GetObject(c, ref.Bucket, ref.ObjectName, mc.GetObjectOptions{})
	if err != nil {
		return "", err
	}
	defer obj.Close()
	b, err := io.ReadAll(obj)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Delete removes the object an S3 paste points to.
func (o *Objects) Delete(p *store.Paste) error {
	ref, err := o.ParseRef(p)
	if err != nil {
		return err
	}
	c, cancel := ctx()
	defer cancel()
	return o.client.RemoveObject(c, ref.Bucket, ref.ObjectName, mc.RemoveObjectOptions{})
}
