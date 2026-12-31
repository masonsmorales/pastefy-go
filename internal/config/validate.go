package config

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type kind int

const (
	kindBool kind = iota
	kindInt
	kindSize
	kindChoice
	kindPattern
	kindURL
)

// setting is one environment variable with a fixed form: its config key, what it accepts and the default the code
// uses. A nil def means "not set" (the feature is off or the code works the default out).
type setting struct {
	env, key    string
	kind        kind
	def         *string
	defaultText string
	min, max    int64
	choices     []string
	pattern     *regexp.Regexp
	expected    string
}

func (s setting) describeDefault() string {
	if s.defaultText != "" {
		return s.defaultText
	}
	if s.def == nil {
		return "not set"
	}
	return *s.def
}

func ptr(s string) *string { return &s }

const noMax = math.MaxInt64

func boolSetting(env, key string, def *string) setting {
	return setting{env: env, key: key, kind: kindBool, def: def, expected: "true or false"}
}

func intSetting(env, key string, def *string, min, max int64) setting {
	expected := "a whole number from " + strconv.FormatInt(min, 10) + " to " + strconv.FormatInt(max, 10)
	if max == noMax {
		expected = "a whole number of at least " + strconv.FormatInt(min, 10)
	}
	return setting{env: env, key: key, kind: kindInt, def: def, min: min, max: max, expected: expected}
}

func computedInt(env, key, defaultText string, min, max int64) setting {
	s := intSetting(env, key, nil, min, max)
	s.defaultText = defaultText
	return s
}

func choiceSetting(env, key string, def string, choices ...string) setting {
	return setting{env: env, key: key, kind: kindChoice, def: ptr(def), choices: choices, expected: "one of " + strings.Join(choices, ", ")}
}

func urlSetting(env, key string, def *string) setting {
	return setting{env: env, key: key, kind: kindURL, def: def, expected: "an http:// or https:// URL"}
}

const portMax = 65535

// settings lists every environment variable whose value has a fixed form. Free text (names, paths, secrets) isn't
// checked, and values of secrets are never logged. Kept in step with the Java server's ConfigValidator.
var settings = []setting{
	intSetting("HTTP_SERVER_PORT", "http.server.port", ptr("80"), 1, portMax),
	intSetting("HTTP_SERVER_MIN_THREADS", "http.server.min.threads", ptr("8"), 1, noMax),
	computedInt("HTTP_SERVER_MIN_MAXTHREADS", "http.server.min.maxthreads", "CPU count x HTTP_SERVER_MIN_MAXTHREADS_CPU_MULTIPLIER", 1, noMax),
	intSetting("HTTP_SERVER_MIN_MAXTHREADS_CPU_MULTIPLIER", "http.server.min.maxthreadscpumultiplier", ptr("4"), 1, noMax),
	urlSetting("SERVER_NAME", "server.name", ptr("http://localhost")),

	choiceSetting("DATABASE_DRIVER", "database.driver", "none", "mysql", "sqlite"),
	intSetting("DATABASE_PORT", "database.port", ptr("3306"), 1, portMax),
	intSetting("DATABASE_POOL_MIN", "database.pool.min", ptr("20"), 1, noMax),
	intSetting("DATABASE_POOL_MAX", "database.pool.max", ptr("50"), 1, noMax),
	boolSetting("DATABASE_CUSTOMPARAMS_CACHE_PREP_STMTS", "database.customparams.cachePrepStmts", nil),
	intSetting("DATABASE_CUSTOMPARAMS_PREP_STMT_CACHE_SIZE", "database.customparams.prepStmtCacheSize", nil, 0, noMax),
	intSetting("DATABASE_CUSTOMPARAMS_PREP_STMT_CACHE_SQL_LIMIT", "database.customparams.prepStmtCacheSqlLimit", nil, 0, noMax),
	boolSetting("DATABASE_CUSTOMPARAMS_USE_SERVER_PREP_STMTS", "database.customparams.useServerPrepStmts", nil),
	boolSetting("DATABASE_CUSTOMPARAMS_CACHE_RESULT_SET_METADATA", "database.customparams.cacheResultSetMetadata", nil),
	boolSetting("DATABASE_CUSTOMPARAMS_CACHE_SERVER_CONFIGURATION", "database.customparams.cacheServerConfiguration", nil),
	boolSetting("DATABASE_CUSTOMPARAMS_MAINTAIN_TIME_STATS", "database.customparams.maintainTimeStats", nil),
	boolSetting("PASTEFY_AUTOMIGRATE", "pastefy.automigrate", ptr("true")),

	{env: "OAUTH2_MICROSOFT_TENANT", key: "oauth2.microsoft.tenant", kind: kindPattern, def: ptr("consumers"),
		pattern: regexp.MustCompile(`^[A-Za-z0-9.-]{1,100}$`), expected: "consumers, common, organizations, a tenant ID or a domain"},
	urlSetting("OAUTH2_OIDC_AUTH_ENDPOINT", "oauth2.oidc.authendpoint", nil),
	urlSetting("OAUTH2_OIDC_TOKEN_ENDPOINT", "oauth2.oidc.tokenendpoint", nil),
	urlSetting("OAUTH2_OIDC_USERINFO_ENDPOINT", "oauth2.oidc.userinfoendpoint", nil),

	boolSetting("PASTEFY_LOCAL_AUTH", "pastefy.localauth", ptr("true")),
	boolSetting("PASTEFY_LOCAL_REGISTRATION", "pastefy.localauth.registration", ptr("true")),
	intSetting("PASTEFY_SESSION_IDLE_MINUTES", "pastefy.session.idleminutes", ptr("480"), 1, noMax),
	intSetting("PASTEFY_SESSION_MAX_HOURS", "pastefy.session.maxhours", ptr("12"), 1, noMax),
	intSetting("PASTEFY_REMEMBER_ME_DAYS", "pastefy.session.rememberdays", ptr("30"), 1, noMax),
	{env: "PASTEFY_UPLOAD_MAX_SIZE", key: "pastefy.upload.maxsize", kind: kindSize, def: ptr("10MB"),
		expected: "a size such as 10MB, 512KB, 1GB or a number of bytes (0 turns uploads off)"},
	{env: "PASTEFY_PASTE_MAX_SIZE", key: "pastefy.paste.maxsize", kind: kindSize, def: ptr("10MB"),
		expected: "a size such as 10MB, 512KB, 1GB or a number of bytes (0 means no limit)"},
	{env: "PASTEFY_TRUSTED_PROXIES", key: "pastefy.trustedproxies", kind: kindPattern,
		pattern:  regexp.MustCompile(`^\s*[0-9A-Fa-f:.]+(/[0-9]{1,3})?(\s*,\s*[0-9A-Fa-f:.]+(/[0-9]{1,3})?)*\s*,?\s*$`),
		expected: "a comma-separated list of IP addresses or CIDR ranges, such as 172.16.0.0/12,127.0.0.1"},

	choiceSetting("SMTP_SECURITY", "smtp.security", "starttls", "starttls", "ssl", "none"),
	computedInt("SMTP_PORT", "smtp.port", "587, or 465 when SMTP_SECURITY is ssl", 1, portMax),

	boolSetting("PASTEFY_LOGIN_REQUIRED", "pastefy.loginrequired", ptr("false")),
	boolSetting("PASTEFY_LOGIN_REQUIRED_CREATE", "pastefy.loginrequired.create", ptr("false")),
	boolSetting("PASTEFY_LOGIN_REQUIRED_READ", "pastefy.loginrequired.read", ptr("false")),
	boolSetting("PASTEFY_GRANT_ACCESS_REQUIRED", "pastefy.grantaccessrequired", ptr("false")),
	boolSetting("PASTEFY_LIST_PASTES", "pastefy.listpastes", ptr("false")),
	boolSetting("PASTEFY_PUBLIC_STATS", "pastefy.publicstats", ptr("false")),
	boolSetting("PASTEFY_PUBLIC_PASTES", "pastefy.publicpastes", ptr("true")),
	boolSetting("PASTEFY_ANONYMOUS_TAG_EDITING", "pastefy.tags.anonymousediting", ptr("false")),
	boolSetting("PASTEFY_ENCRYPTION_DEFAULT", "pastefy.encryption.default", ptr("false")),
	boolSetting("PASTEFY_META_TAGS", "pastefy.metatags", ptr("false")),
	intSetting("PASTEFY_META_TAGS_PREVIEW_LENGTH", "pastefy.metatags.previewlength", ptr("4096"), 0, noMax),
	intSetting("PASTEFY_PAGINATION_PAGE_LIMIT", "pastefy.paginaton.pagelimit", ptr("50"), 1, noMax),
	boolSetting("PASTEFY_DEV", "pastefy.dev", ptr("false")),
	intSetting("RATELIMITER_MILLIS", "ratelimiter.millis", nil, 1, noMax),
	intSetting("RATELIMITER_LIMIT", "ratelimiter.limit", ptr("5"), 1, noMax),

	urlSetting("ELASTICSEARCH_URL", "elasticsearch.url", nil),

	intSetting("REDIS_PORT", "redis.port", ptr("6379"), 1, portMax),
	intSetting("REDIS_POOL_MAX", "redis.pool.max", ptr("128"), 1, noMax),
	intSetting("REDIS_POOL_MAX_IDLE", "redis.pool.maxidle", ptr("64"), 0, noMax),
	intSetting("REDIS_POOL_MIN_IDLE", "redis.pool.minidle", ptr("16"), 0, noMax),
	boolSetting("REDIS_POOL_TEXT_ON_BORROW", "redis.pool.textonborrow", ptr("true")),
	boolSetting("REDIS_POOL_TEST_WHILE_IDLE", "redis.pool.testwhileitdle", ptr("true")),
	intSetting("REDIS_POOL_TIME_BETWEEN_EVICTION_MILLIS", "redis.pool.timebetweenevictionrunsmillis", ptr("30000"), math.MinInt32, math.MaxInt32),
	intSetting("REDIS_POOL_MIN_EVICTABLE_IDLE_TIME_MILLIS", "redis.pool.minevictableIdletimemillis", ptr("60000"), math.MinInt32, math.MaxInt32),
	intSetting("REDIS_POOL_TIMEOUT", "redis.pool.timeout", ptr("1000"), 0, noMax),

	intSetting("MINIO_POOL", "minio.pool", ptr("50"), 1, noMax),
	intSetting("MINIO_PASTESIZE_THRESHOLD", "minio.pastesize.threshold", ptr("-1"), -1, noMax),

	choiceSetting("AI_PROVIDER", "ai.provider", "", "anthropic", "google"),
	intSetting("AI_ENGAGEMENT_THRESHOLD", "ai.engagement.threshold", ptr("100"), 1, noMax),
	intSetting("AI_JOB_WORKERS", "ai.jobs.workers", ptr("2"), 1, noMax),
	intSetting("AI_JOB_POLL_INTERVAL_MILLIS", "ai.jobs.pollintervalmillis", ptr("5000"), 1, noMax),
	boolSetting("AI_JOB_SWEEPER_ENABLED", "ai.jobs.sweeperenabled", ptr("false")),
	intSetting("AI_JOB_SWEEP_INTERVAL_MILLIS", "ai.jobs.sweepintervalmillis", ptr("300000"), 1, noMax),
	intSetting("AI_JOB_LEASE_SECONDS", "ai.jobs.leaseseconds", ptr("120"), 1, noMax),
	intSetting("AI_JOB_MAX_ATTEMPTS", "ai.jobs.maxattempts", ptr("3"), 1, noMax),
	intSetting("AI_JOB_RETRY_DELAY_SECONDS", "ai.jobs.retrydelayseconds", ptr("60"), 0, noMax),

	urlSetting("ANALYTICS_CLICKHOUSE_URL", "analytics.clickhouse.url", nil),
	boolSetting("ANALYTICS_CLICKHOUSE_AUTOMIGRATE", "analytics.clickhouse.automigrate", ptr("true")),
	intSetting("ANALYTICS_RETENTION_DAYS", "analytics.retentiondays", ptr("90"), 1, noMax),
	intSetting("ANALYTICS_BATCH_SIZE", "analytics.batchsize", ptr("1000"), 1, noMax),
	intSetting("ANALYTICS_FLUSH_INTERVAL_MILLIS", "analytics.flushintervalmillis", ptr("1000"), 1, noMax),
	intSetting("ANALYTICS_QUEUE_CAPACITY", "analytics.queuecapacity", ptr("100000"), 1, noMax),
	intSetting("ANALYTICS_HTTP_CONNECT_TIMEOUT_MILLIS", "analytics.http.connecttimeoutmillis", ptr("2000"), 1, noMax),
	intSetting("ANALYTICS_HTTP_REQUEST_TIMEOUT_MILLIS", "analytics.http.requesttimeoutmillis", ptr("5000"), 1, noMax),
	choiceSetting("ANALYTICS_IP_SOURCE", "analytics.ipsource", "direct", "direct", "x-forwarded-for", "xff", "cloudflare", "cf-connecting-ip"),
	boolSetting("ANALYTICS_TRACK_BOTS", "analytics.trackbots", ptr("true")),
}

// Validate checks the settings with a fixed form. A value that isn't accepted is logged as
// "CONFIG ERROR: NAME="value" isn't valid (expected ...). Using the default instead: ...", and the default is used,
// so the server keeps running. Surrounding spaces and one pair of matching quotes are removed first, and an empty
// value counts as not set. It returns the messages.
func Validate(c *Config, logf func(string)) []string {
	var problems []string
	for _, s := range settings {
		raw, ok := c.Lookup(s.key)
		if !ok {
			continue
		}
		value := strings.TrimSpace(Unquote(strings.TrimSpace(raw)))
		if value == "" {
			c.Unset(s.key)
			continue
		}
		if normalized, ok := check(s, value); ok {
			if normalized != raw {
				c.Set(s.key, normalized)
			}
			continue
		}
		msg := "CONFIG ERROR: " + s.env + "=\"" + printable(value) + "\" isn't valid (expected " + s.expected +
			"). Using the default instead: " + s.describeDefault() + "."
		problems = append(problems, msg)
		if logf != nil {
			logf(msg)
		}
		if s.def == nil {
			c.Unset(s.key)
		} else {
			c.Set(s.key, *s.def)
		}
	}
	return problems
}

func check(s setting, value string) (string, bool) {
	switch s.kind {
	case kindBool:
		v := strings.ToLower(value)
		return v, v == "true" || v == "false"
	case kindInt:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < s.min || n > s.max || n > math.MaxInt32 || n < math.MinInt32 {
			return "", false
		}
		return strconv.FormatInt(n, 10), true
	case kindSize:
		return value, ParseSize(value) >= 0
	case kindChoice:
		v := strings.ToLower(value)
		for _, c := range s.choices {
			if c == v {
				return v, true
			}
		}
		return "", false
	case kindPattern:
		return value, s.pattern.MatchString(value)
	case kindURL:
		return value, IsHTTPURL(value)
	}
	return value, true
}

// IsHTTPURL reports whether value is an absolute http:// or https:// URL with a host.
func IsHTTPURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Hostname() != ""
}

// Unquote removes one pair of matching surrounding quotes ("..." or '...'), as .env files allow.
func Unquote(value string) string {
	if len(value) >= 2 {
		first, last := value[0], value[len(value)-1]
		if (first == '"' || first == '\'') && first == last {
			return value[1 : len(value)-1]
		}
	}
	return value
}

// printable keeps a logged value to one readable line.
func printable(value string) string {
	v := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, value)
	v = strings.ReplaceAll(v, `"`, `\"`)
	if r := []rune(v); len(r) > 100 {
		v = string(r[:100]) + "..."
	}
	return v
}

var sizePattern = regexp.MustCompile(`^(\d+)\s*([kmgt]?)(i?b)?$`)

// DefaultUploadMaxSize is 10 MB (binary).
const DefaultUploadMaxSize int64 = 10 * 1024 * 1024

// ParseSize reads a size such as 10MB, 512KB, 1GB or a plain number of bytes. KB, MB and GB are binary
// (1 MB = 1,048,576 bytes). It returns -1 when the value can't be read.
func ParseSize(value string) int64 {
	m := sizePattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(value)))
	if m == nil {
		return -1
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return -1
	}
	shift := map[string]uint{"k": 10, "m": 20, "g": 30, "t": 40}[m[2]]
	if shift > 0 && n > (math.MaxInt64>>shift) {
		return -1
	}
	return n << shift
}

// HumanSize formats bytes as "10 MB", "1.5 GB" or "512 bytes".
func HumanSize(bytes int64) string {
	if bytes < 1024 {
		return strconv.FormatInt(bytes, 10) + " bytes"
	}
	units := []string{"KB", "MB", "GB", "TB"}
	v := float64(bytes)
	i := -1
	for {
		v /= 1024
		i++
		if !(v >= 1024 && i < len(units)-1) {
			break
		}
	}
	if v == math.Floor(v) {
		return strconv.FormatInt(int64(v), 10) + " " + units[i]
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " " + units[i]
}
