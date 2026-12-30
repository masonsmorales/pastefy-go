package analytics

import (
	"net/url"
	"strings"
)

// UserAgent is what a visit's User-Agent header says about the visitor.
type UserAgent struct {
	Browser    string // EDGE, FIREFOX, CHROME, SAFARI, CURL, BOT or UNKNOWN
	DeviceType string // TABLET, MOBILE, BOT or DESKTOP
	OS         string // WINDOWS, IOS, ANDROID, MACOS, LINUX or UNKNOWN
	Bot        bool
}

func containsAny(value string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(value, n) {
			return true
		}
	}
	return false
}

// ParseUserAgent classifies a User-Agent header with the Java server's simple substring rules.
func ParseUserAgent(raw string) UserAgent {
	r := UserAgent{Browser: "UNKNOWN", DeviceType: "DESKTOP", OS: "UNKNOWN"}
	ua := strings.ToLower(raw)
	r.Bot = containsAny(ua, "bot", "crawler", "spider", "slurp", "preview", "wget", "curl/", "httpclient", "python-requests", "uptime", "monitoring")
	switch {
	case containsAny(ua, "ipad", "tablet"):
		r.DeviceType = "TABLET"
	case containsAny(ua, "mobile", "iphone", "android"):
		r.DeviceType = "MOBILE"
	case r.Bot:
		r.DeviceType = "BOT"
	}
	switch {
	case strings.Contains(ua, "edg/"):
		r.Browser = "EDGE"
	case strings.Contains(ua, "firefox/"):
		r.Browser = "FIREFOX"
	case strings.Contains(ua, "chrome/") || strings.Contains(ua, "crios/"):
		r.Browser = "CHROME"
	case strings.Contains(ua, "safari/"):
		r.Browser = "SAFARI"
	case strings.Contains(ua, "curl/"):
		r.Browser = "CURL"
	case r.Bot:
		r.Browser = "BOT"
	}
	switch {
	case strings.Contains(ua, "windows"):
		r.OS = "WINDOWS"
	case containsAny(ua, "iphone", "ipad", "ios"):
		r.OS = "IOS"
	case strings.Contains(ua, "android"):
		r.OS = "ANDROID"
	case containsAny(ua, "mac os", "macintosh"):
		r.OS = "MACOS"
	case strings.Contains(ua, "linux"):
		r.OS = "LINUX"
	}
	return r
}

const maxRefererHostLength = 253

// RefererHost returns the lower-cased host of a Referer header, or "" when there is none or it can't be read.
func RefererHost(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if host == "" || len(host) > maxRefererHostLength {
		return ""
	}
	return strings.ToLower(host)
}

// Acquisition classifies where a visit came from.
func Acquisition(refererHost, requestHost string) string {
	if strings.TrimSpace(refererHost) == "" {
		return "DIRECT"
	}
	own := strings.ToLower(strings.Split(requestHost, ":")[0])
	switch {
	case refererHost == own:
		return "INTERNAL"
	case containsAny(refererHost, "google.", "bing.", "duckduckgo.", "yahoo.", "ecosia.", "brave."):
		return "ORGANIC_SEARCH"
	case containsAny(refererHost, "github.com", "gitlab.com"):
		return "DEVELOPER_REFERRAL"
	case containsAny(refererHost, "twitter.com", "x.com", "facebook.com", "linkedin.com", "reddit.com", "mastodon.", "bsky.app"):
		return "SOCIAL"
	}
	return "REFERRAL"
}
