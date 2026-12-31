// Package analytics records paste visits in ClickHouse (over its HTTP interface) when ANALYTICS_CLICKHOUSE_URL and
// ANALYTICS_IP_HASH_SALT are set, and answers the /api/v2/analytics queries. It is a port of the Java server's
// AnalyticsService, AnalyticsQuery, AnalyticsResponse and AnalyticsController. Visitor IPs are never stored: only a
// salted SHA-256 hash (its first 8 bytes) is kept.
package analytics

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oschwald/geoip2-golang"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// clickHouseTime is the DateTime64(3) text form, in UTC.
const clickHouseTime = "2006-01-02 15:04:05.000"

// Service queues visits, writes them to ClickHouse in batches and runs the report queries (app.Analytics).
type Service struct {
	http           *http.Client
	url            string
	database       string
	table          string
	authHeader     string
	ipSalt         string
	ipSource       string
	ipHeader       string
	trackBots      bool
	batchSize      int
	flushInterval  time.Duration
	requestTimeout time.Duration
	queue          chan *VisitEvent
	geo            *geoip2.Reader
	dropped        atomic.Int64
	writerFailures atomic.Int64
	// Now returns the current time (replaceable in tests).
	Now func() time.Time
}

// VisitEvent is one row of the visits table, written as JSONEachRow. Null fields are left out.
type VisitEvent struct {
	PasteKey        string  `json:"paste_key"`
	PasteVisibility string  `json:"paste_visibility"`
	PasteUserID     *string `json:"paste_user_id,omitempty"`
	VisitType       string  `json:"visit_type"`
	VisitedAt       string  `json:"visited_at"`
	Country         string  `json:"country"`
	Region          string  `json:"region"`
	City            string  `json:"city"`
	VisitorUserID   *string `json:"visitor_user_id,omitempty"`
	Browser         string  `json:"browser"`
	DeviceType      string  `json:"device_type"`
	OS              string  `json:"os"`
	IPHash          *uint64 `json:"ip_hash,omitempty"`
	RefererHost     string  `json:"referer_host"`
	Acquisition     string  `json:"acquisition"`
	IsBot           int     `json:"is_bot"`
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func identifier(v string) (string, error) {
	if !identifierPattern.MatchString(v) {
		return "", fmt.Errorf("Invalid ClickHouse identifier: %s", v)
	}
	return v, nil
}

// New sets up analytics from the ANALYTICS_* settings. It returns nil when analytics is off: no ClickHouse URL, no
// IP hash salt (logged), or a failed setup such as an unreachable ClickHouse while creating the table (logged).
func New(cfg *config.Config) *Service {
	if !cfg.Has("analytics.clickhouse.url") {
		return nil
	}
	if strings.TrimSpace(cfg.Get("analytics.iphashsalt", "")) == "" {
		log.Println("WARNING: Analytics disabled: ANALYTICS_IP_HASH_SALT must be configured.")
		return nil
	}
	s, err := newService(cfg)
	if err != nil {
		log.Printf("SEVERE: Analytics disabled: initialization failed: %v", err)
		return nil
	}
	return s
}

func newService(cfg *config.Config) (*Service, error) {
	s := &Service{Now: time.Now}
	var err error
	s.url = cfg.Get("analytics.clickhouse.url", "")
	if _, err := url.Parse(s.url); err != nil {
		return nil, err
	}
	if s.database, err = identifier(cfg.Get("analytics.clickhouse.database", "default")); err != nil {
		return nil, err
	}
	if s.table, err = identifier(cfg.Get("analytics.clickhouse.table", "pastefy_analytics_visits")); err != nil {
		return nil, err
	}
	s.ipSalt = cfg.Get("analytics.iphashsalt", "")
	s.ipSource = strings.ToLower(cfg.Get("analytics.ipsource", "direct"))
	s.ipHeader = cfg.Get("analytics.ipheader", "")
	s.trackBots = strings.EqualFold(cfg.Get("analytics.trackbots", "true"), "true")
	s.batchSize = max(1, cfg.Int("analytics.batchsize", 1000))
	s.queue = make(chan *VisitEvent, max(s.batchSize, cfg.Int("analytics.queuecapacity", 100000)))
	s.requestTimeout = time.Duration(cfg.Int("analytics.http.requesttimeoutmillis", 5000)) * time.Millisecond
	s.flushInterval = time.Duration(max(1, cfg.Int("analytics.flushintervalmillis", 1000))) * time.Millisecond
	connect := time.Duration(cfg.Int("analytics.http.connecttimeoutmillis", 2000)) * time.Millisecond
	s.http = &http.Client{Transport: &http.Transport{
		Proxy:       http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{Timeout: connect}).DialContext,
	}}
	user := cfg.Get("analytics.clickhouse.user", "default")
	password := cfg.Get("analytics.clickhouse.password", "")
	s.authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	s.geo = openGeoIP(cfg.Get("analytics.geoip.mmdbpath", ""))
	if strings.EqualFold(cfg.Get("analytics.clickhouse.automigrate", "true"), "true") {
		if err := s.createTable(max(1, cfg.Int("analytics.retentiondays", 90))); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func openGeoIP(path string) *geoip2.Reader {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	r, err := geoip2.Open(path)
	if err != nil {
		log.Printf("WARNING: GeoIP database could not be loaded; location fields stay empty: %v", err)
		return nil
	}
	return r
}

// TrackBots reports ANALYTICS_TRACK_BOTS.
func (s *Service) TrackBots() bool { return s.trackBots }

func (s *Service) fullTable() string { return s.database + "." + s.table }

func (s *Service) createTable(retentionDays int) error {
	_, err := s.execute("CREATE TABLE IF NOT EXISTS "+s.fullTable()+" ("+
		"paste_key FixedString(8), paste_visibility LowCardinality(String), paste_user_id Nullable(FixedString(8)), "+
		"visit_type LowCardinality(String), visited_at DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)), "+
		"country LowCardinality(String), region LowCardinality(String), city LowCardinality(String), "+
		"visitor_user_id Nullable(FixedString(8)), browser LowCardinality(String), device_type LowCardinality(String), "+
		"os LowCardinality(String), ip_hash Nullable(UInt64), referer_host String, "+
		"acquisition LowCardinality(String), is_bot UInt8"+
		") ENGINE = MergeTree PARTITION BY toYYYYMM(visited_at) ORDER BY (paste_key, visited_at) "+
		"TTL visited_at + INTERVAL "+strconv.Itoa(retentionDays)+" DAY DELETE", "")
	return err
}

// Start runs the batch writer until ctx ends; what is still queued then is written once more.
func (s *Service) Start(ctx context.Context) {
	t := time.NewTimer(s.flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.Flush()
			return
		case <-t.C:
			s.Flush()
			t.Reset(s.flushInterval)
		}
	}
}

// Track queues a visit of type "PAGE" or "RAW". Bots are skipped when ANALYTICS_TRACK_BOTS is false; when the queue
// is full the visit is dropped (and counted in the log).
func (s *Service) Track(c *httpx.Ctx, p *store.Paste, visitor *store.User, visitType string) {
	ua := ParseUserAgent(c.Header("User-Agent"))
	if !s.trackBots && ua.Bot {
		return
	}
	ip := s.resolveIP(c)
	country, region, city := s.lookupGeo(ip)
	referer := RefererHost(c.Header("Referer"))
	host := c.R.Host // Go keeps the Host header here, not in the header map
	e := &VisitEvent{
		PasteKey:        p.Key,
		PasteVisibility: p.GetVisibility(),
		PasteUserID:     p.UserID,
		VisitType:       visitType,
		VisitedAt:       s.Now().UTC().Format(clickHouseTime),
		Country:         country,
		Region:          region,
		City:            city,
		Browser:         ua.Browser,
		DeviceType:      ua.DeviceType,
		OS:              ua.OS,
		IPHash:          s.HashIP(ip),
		RefererHost:     referer,
		Acquisition:     Acquisition(referer, host),
	}
	if visitor != nil {
		e.VisitorUserID = store.Ptr(visitor.ID)
	}
	if ua.Bot {
		e.IsBot = 1
	}
	s.offer(e)
}

func (s *Service) offer(e *VisitEvent) {
	select {
	case s.queue <- e:
	default:
		if n := s.dropped.Add(1); n == 1 || n%1000 == 0 {
			log.Printf("WARNING: Analytics queue is full; dropped %d visit event(s).", n)
		}
	}
}

// Flush writes the queued visits in batches of ANALYTICS_BATCH_SIZE. When a write fails, the batch goes back into
// the queue for the next run.
func (s *Service) Flush() {
	for {
		batch := make([]*VisitEvent, 0, s.batchSize)
	drain:
		for len(batch) < s.batchSize {
			select {
			case e := <-s.queue:
				batch = append(batch, e)
			default:
				break drain
			}
		}
		if len(batch) == 0 {
			return
		}
		var body strings.Builder
		for _, e := range batch {
			b, _ := json.Marshal(e)
			body.Write(b)
			body.WriteByte('\n')
		}
		if _, err := s.execute("INSERT INTO "+s.fullTable()+" FORMAT JSONEachRow", body.String()); err != nil {
			if n := s.writerFailures.Add(1); n == 1 || n%60 == 0 {
				log.Printf("WARNING: Could not write analytics batch (%d consecutive failure(s)): %v", n, err)
			}
			for _, e := range batch {
				s.offer(e)
			}
			return
		}
		s.writerFailures.Store(0)
		if len(s.queue) < s.batchSize {
			return
		}
	}
}

// execute sends a statement to ClickHouse's HTTP interface (the SQL in the query string, the data in the body).
func (s *Service) execute(sql, body string) (string, error) {
	sep := "?"
	if strings.Contains(s.url, "?") {
		sep = "&"
	}
	u := s.url + sep + "database=" + url.QueryEscape(s.database) + "&query=" + url.QueryEscape(sql)
	ctx, cancel := context.WithTimeout(context.Background(), s.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("ClickHouse request failed: %w", err)
	}
	req.Header.Set("Authorization", s.authHeader)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	res, err := s.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("ClickHouse request failed: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return "", fmt.Errorf("ClickHouse request failed: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("ClickHouse returned %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return string(b), nil
}

// resolveIP finds the visitor's IP: from ANALYTICS_IP_HEADER when set, otherwise as ANALYTICS_IP_SOURCE says
// (direct connection, X-Forwarded-For or CF-Connecting-IP). Only the first address of a list counts; a port is
// dropped.
func (s *Service) resolveIP(c *httpx.Ctx) string {
	var value string
	switch {
	case strings.TrimSpace(s.ipHeader) != "":
		value = c.Header(s.ipHeader)
	case s.ipSource == "x-forwarded-for" || s.ipSource == "xff":
		value = c.Header("X-Forwarded-For")
	case s.ipSource == "cloudflare" || s.ipSource == "cf-connecting-ip":
		value = c.Header("CF-Connecting-IP")
	default:
		value = httpx.RemoteIP(c.R)
	}
	return NormalizeIP(value)
}

// NormalizeIP takes the first address of a comma-separated list and removes IPv6 brackets or an IPv4 port.
func NormalizeIP(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	value = strings.TrimSpace(strings.Split(value, ",")[0])
	if strings.HasPrefix(value, "[") && strings.Contains(value, "]") {
		return value[1:strings.Index(value, "]")]
	}
	if strings.Count(value, ":") == 1 && strings.Contains(value, ".") {
		return value[:strings.Index(value, ":")]
	}
	return value
}

// HashIP returns the first 8 bytes of SHA-256("<salt>:<ip>") as an unsigned number, or nil without an IP.
func (s *Service) HashIP(ip string) *uint64 {
	if strings.TrimSpace(ip) == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(s.ipSalt + ":" + ip))
	v := binary.BigEndian.Uint64(sum[:8])
	return &v
}

func (s *Service) lookupGeo(ip string) (country, region, city string) {
	if s.geo == nil || strings.TrimSpace(ip) == "" {
		return "", "", ""
	}
	addr := net.ParseIP(ip)
	if addr == nil {
		return "", "", ""
	}
	rec, err := s.geo.City(addr)
	if err != nil || rec == nil {
		return "", "", ""
	}
	country = rec.Country.IsoCode
	if n := len(rec.Subdivisions); n > 0 {
		region = rec.Subdivisions[n-1].IsoCode
	}
	city = rec.City.Names["en"]
	return country, region, city
}

// rows reads a JSONEachRow answer.
func rows(body string) ([]map[string]any, error) {
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row map[string]any
		d := json.NewDecoder(strings.NewReader(line))
		d.UseNumber()
		if err := d.Decode(&row); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, sc.Err()
}

// long reads a number column; ClickHouse quotes 64-bit integers in JSON by default.
func long(row map[string]any, key string) (int64, error) {
	switch v := row[key].(type) {
	case json.Number:
		return v.Int64()
	case string:
		return strconv.ParseInt(v, 10, 64)
	}
	return 0, errors.New("ClickHouse answer has no " + key)
}

func text(row map[string]any, key string) string {
	switch v := row[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case nil:
		return ""
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}
