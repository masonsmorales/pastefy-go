// Package config reads Pastefy's settings from the process environment and an optional .env file.
//
// It follows the Java server's rules: every variable is turned into a lower-case, dot-separated key, either through
// the fixed mapping in mapping.go (OAUTH2_GOOGLE_CLIENT_ID becomes oauth2.google.id) or, for names that aren't
// mapped, by lower-casing the name and replacing "_" with "." (DATABASE_HOST becomes database.host). Variables in
// the real environment win over the same variable in .env.
package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Config holds the settings as lower-case dotted keys.
type Config struct {
	mu     sync.RWMutex
	values map[string]string
}

// New returns an empty configuration. Tests use it with Set.
func New() *Config {
	return &Config{values: map[string]string{}}
}

// Load reads envFile (when it exists) and then the given environment (os.Environ() form), applies the variable
// mapping and validates the values (see Validate). Problems are passed to logf.
func Load(envFile string, environ []string, logf func(string)) *Config {
	values := map[string]string{}
	if envFile != "" {
		// .env entries (read line by line; a bad line is logged and skipped), with the real environment on top below
		if data, err := os.ReadFile(envFile); err == nil {
			for k, v := range ParseEnvFile(string(data), filepath.Base(envFile), logf) {
				values[k] = v
			}
		} else if !errors.Is(err, fs.ErrNotExist) && logf != nil {
			logf("CONFIG ERROR: " + filepath.Base(envFile) + " couldn't be read (" + ioErrorKind(err) + "). Its settings aren't used.")
		}
	}
	for _, kv := range environ {
		k, v, found := strings.Cut(kv, "=")
		if !found || k == "" {
			continue
		}
		values[k] = v
	}

	c := New()
	for name, value := range values {
		key := MapVariable(name)
		if key == "" {
			continue
		}
		c.values[strings.ToLower(key)] = value
	}
	Validate(c, logf)
	return c
}

// MapVariable turns an environment variable name into its config key, or "" when the name maps to itself (for
// example a name that is already dotted and lower case, such as http.server.port, which the Java server ignored too).
func MapVariable(name string) string {
	if key, ok := variableMapping[name]; ok && key != name {
		return key
	}
	key := strings.ReplaceAll(strings.ToLower(name), "_", ".")
	if key == name {
		return ""
	}
	return key
}

func norm(key string) string { return strings.ToLower(key) }

// Has reports whether the key is set (an empty value counts as set, as in the Java server, except for the
// validated settings, where Validate removes empty values).
func (c *Config) Has(key string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.values[norm(key)]
	return ok
}

// Get returns the value, or def when the key isn't set.
func (c *Config) Get(key, def string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if v, ok := c.values[norm(key)]; ok {
		return v
	}
	return def
}

// Lookup returns the value and whether it is set.
func (c *Config) Lookup(key string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.values[norm(key)]
	return v, ok
}

// Int returns the value as a whole number, or def when it isn't set or isn't a number.
func (c *Config) Int(key string, def int) int {
	v, ok := c.Lookup(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

// Bool reads a true/false setting the way the Java server did: only "true" (any case) counts as true; when the key
// isn't set, def is used.
func (c *Config) Bool(key string, def bool) bool {
	v, ok := c.Lookup(key)
	if !ok {
		return def
	}
	return strings.EqualFold(strings.TrimSpace(v), "true")
}

// Set stores a value.
func (c *Config) Set(key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[norm(key)] = value
}

// Unset removes a key.
func (c *Config) Unset(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.values, norm(key))
}

// Prefix returns every key under prefix ("database.customparams" gives the keys after "database.customparams.").
func (c *Config) Prefix(prefix string) map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	p := norm(prefix) + "."
	out := map[string]string{}
	for k, v := range c.values {
		if strings.HasPrefix(k, p) {
			out[strings.TrimPrefix(k, p)] = v
		}
	}
	return out
}

// Keys returns all keys, sorted.
func (c *Config) Keys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	keys := make([]string, 0, len(c.values))
	for k := range c.values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ServerName is the public origin used to build absolute links (SERVER_NAME, default http://localhost).
func (c *Config) ServerName() string {
	return c.Get("server.name", "http://localhost")
}

// ioErrorKind names a file error without its path, for example "permission denied".
func ioErrorKind(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
