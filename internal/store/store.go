package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"math/big"
	"runtime/debug"
	"sync"
)

// ContentCache is the optional Redis cache for frequently read paste contents.
type ContentCache interface {
	IncreaseAccessCount(p *Paste)
	AccessCount(p *Paste) int64
	SetContent(p *Paste, content string)
	Content(p *Paste) (string, bool)
	Delete(p *Paste)
}

// ObjectStore keeps paste contents in S3-compatible storage (MinIO).
type ObjectStore interface {
	// Store uploads the paste's content and returns the JSON reference saved in the content column.
	Store(p *Paste, content string) (string, error)
	// Fetch reads the content a reference points to.
	Fetch(p *Paste) (string, error)
	Delete(p *Paste) error
}

// SearchIndex mirrors pastes in Elasticsearch.
type SearchIndex interface {
	StorePaste(p *Paste)
	DeletePaste(p *Paste)
	UpdateTags(p *Paste)
	UpdateEngagement(p *Paste)
	AddStar(p *Paste, u *User)
	RemoveStar(p *Paste, u *User)
}

// FileStore removes uploaded files.
type FileStore interface {
	Delete(relative string)
}

// AIHooks connects the optional AI features.
type AIHooks interface {
	GenerateTagDescription(t *TagListing) (string, error)
	EnqueueIfEligible(p *Paste)
}

// Store is the database plus the optional integrations that react to changes.
type Store struct {
	DB *DB

	Cache   ContentCache // nil when Redis isn't configured
	Objects ObjectStore  // nil when MinIO isn't configured
	Search  SearchIndex  // nil when Elasticsearch isn't configured
	Files   FileStore
	AI      AIHooks // nil when AI is off

	// MinioThreshold is MINIO_PASTESIZE_THRESHOLD: contents longer than this go to S3 (-1: all, when MinIO is on).
	MinioThreshold int

	async chan func()

	// objectLocks holds one *sync.Mutex per paste ID, so that a paste's S3 uploads run one at a time
	objectLocks sync.Map
}

// New wraps a database. Background work (search index updates, S3 uploads) runs on a pool of workers, as the Java
// server's 30-thread executor did.
func New(db *DB) *Store {
	s := &Store{DB: db, MinioThreshold: -1, async: make(chan func(), 10000)}
	for i := 0; i < 30; i++ {
		go s.worker()
	}
	return s
}

func (s *Store) worker() {
	for f := range s.async {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("background task failed: %v\n%s", r, debug.Stack())
				}
			}()
			f()
		}()
	}
}

// Async runs f in the background.
func (s *Store) Async(f func()) {
	select {
	case s.async <- f:
	default:
		go f()
	}
}

const alphaNumeric = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890"

// RandomString returns n random letters and digits from a secure source (the Java server's RandomUtil.string).
func RandomString(n int) string {
	b := make([]byte, n)
	max := big.NewInt(int64(len(alphaNumeric)))
	for i := range b {
		x, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err)
		}
		b[i] = alphaNumeric[x.Int64()]
	}
	return string(b)
}

// SHA256Hex returns the lower-case hex SHA-256 of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
