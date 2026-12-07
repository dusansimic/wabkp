// Package config loads the application settings from environment variables.
//
// All variables use the WABKP_ prefix. Every variable can also be set as
// WABKP_<NAME>_FILE. The value is then read from that file. This works for
// secrets from Docker or Kubernetes.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const prefix = "WABKP_"

// DefaultMemoryLimitMiB is the default of WABKP_MEMORY_LIMIT_MIB.
const DefaultMemoryLimitMiB = 200

// Config holds all settings.
type Config struct {
	HTTPAddr    string
	DatabaseURL string

	S3Endpoint        string
	S3Region          string
	S3Bucket          string
	S3AccessKeyID     string
	S3SecretAccessKey string
	S3PathStyle       bool

	AdminUsername string
	AdminPassword string

	CookieSecure bool
	// TrustedProxies are the reverse proxies whose X-Forwarded-For header is
	// used to find the client IP.
	TrustedProxies []netip.Prefix
	SessionTTL     time.Duration
	SessionIdleTTL time.Duration

	DeviceName             string
	MediaConcurrency       int
	HistoryRequestInterval time.Duration
	InboxRetention         time.Duration
	ExportTTL              time.Duration
	TmpDir                 string

	// MemoryLimitMiB is the soft memory limit of the Go runtime in MiB (0: no
	// limit). The garbage collector works harder near the limit. GOMEMLIMIT,
	// if set, wins.
	MemoryLimitMiB int
	// ShutdownTimeout is the time that the server waits for requests and
	// running tasks when it stops.
	ShutdownTimeout time.Duration

	LogLevel  slog.Level
	LogFormat string
}

// Load reads the settings using os.Getenv and checks them.
func Load() (*Config, error) {
	return load(os.Getenv)
}

type loader struct {
	getenv func(string) string
	errs   []error
}

func load(getenv func(string) string) (*Config, error) {
	l := &loader{getenv: getenv}
	c := &Config{
		HTTPAddr:    l.str("HTTP_ADDR", ":8080"),
		DatabaseURL: l.required("DATABASE_URL"),

		S3Endpoint:        l.required("S3_ENDPOINT"),
		S3Region:          l.str("S3_REGION", "garage"),
		S3Bucket:          l.str("S3_BUCKET", "wabkp"),
		S3AccessKeyID:     l.required("S3_ACCESS_KEY_ID"),
		S3SecretAccessKey: l.required("S3_SECRET_ACCESS_KEY"),
		S3PathStyle:       l.boolean("S3_PATH_STYLE", true),

		AdminUsername: l.str("ADMIN_USERNAME", ""),
		AdminPassword: l.str("ADMIN_PASSWORD", ""),

		CookieSecure:   l.boolean("COOKIE_SECURE", true),
		SessionTTL:     l.duration("SESSION_TTL", 720*time.Hour),
		SessionIdleTTL: l.duration("SESSION_IDLE_TTL", 168*time.Hour),

		DeviceName:             l.str("DEVICE_NAME", "wabkp"),
		MediaConcurrency:       l.integer("MEDIA_CONCURRENCY", 3),
		HistoryRequestInterval: l.duration("HISTORY_REQUEST_INTERVAL", 15*time.Second),
		InboxRetention:         l.duration("INBOX_RETENTION", 0),
		ExportTTL:              l.duration("EXPORT_TTL", 168*time.Hour),
		TmpDir:                 l.str("TMP_DIR", "/tmp/wabkp"),

		ShutdownTimeout: l.duration("SHUTDOWN_TIMEOUT", 30*time.Second),
		MemoryLimitMiB:  l.integer("MEMORY_LIMIT_MIB", DefaultMemoryLimitMiB),

		LogFormat: l.str("LOG_FORMAT", "json"),
	}
	c.TrustedProxies = l.prefixes("TRUSTED_PROXIES")

	var level slog.Level
	if err := level.UnmarshalText([]byte(l.str("LOG_LEVEL", "info"))); err != nil {
		l.errs = append(l.errs, fmt.Errorf("%sLOG_LEVEL: %w", prefix, err))
	}
	c.LogLevel = level

	if c.LogFormat != "json" && c.LogFormat != "text" {
		l.errs = append(l.errs, fmt.Errorf("%sLOG_FORMAT: must be json or text", prefix))
	}
	if c.ShutdownTimeout <= 0 {
		l.errs = append(l.errs, fmt.Errorf("%sSHUTDOWN_TIMEOUT: must be positive", prefix))
	}
	if c.MemoryLimitMiB < 0 {
		l.errs = append(l.errs, fmt.Errorf("%sMEMORY_LIMIT_MIB: must not be negative", prefix))
	}
	if c.MediaConcurrency < 1 {
		l.errs = append(l.errs, fmt.Errorf("%sMEDIA_CONCURRENCY: must be at least 1", prefix))
	}
	if err := errors.Join(l.errs...); err != nil {
		return nil, err
	}
	return c, nil
}

// raw returns the value of WABKP_<name>, or the content of the file in WABKP_<name>_FILE.
func (l *loader) raw(name string) (string, bool) {
	if path := l.getenv(prefix + name + "_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			l.errs = append(l.errs, fmt.Errorf("%s%s_FILE: %w", prefix, name, err))
			return "", false
		}
		return strings.TrimRight(string(data), "\r\n"), true
	}
	if v := l.getenv(prefix + name); v != "" {
		return v, true
	}
	return "", false
}

func (l *loader) str(name, def string) string {
	if v, ok := l.raw(name); ok {
		return v
	}
	return def
}

func (l *loader) required(name string) string {
	v, ok := l.raw(name)
	if !ok {
		// A failed _FILE read already added an error.
		if l.getenv(prefix+name+"_FILE") == "" {
			l.errs = append(l.errs, fmt.Errorf("%s%s is required", prefix, name))
		}
		return ""
	}
	return v
}

func (l *loader) boolean(name string, def bool) bool {
	v, ok := l.raw(name)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s%s: %w", prefix, name, err))
		return def
	}
	return b
}

func (l *loader) integer(name string, def int) int {
	v, ok := l.raw(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s%s: %w", prefix, name, err))
		return def
	}
	return n
}

// prefixes reads a comma separated list of CIDR ranges or single IPs.
func (l *loader) prefixes(name string) []netip.Prefix {
	v, ok := l.raw(name)
	if !ok {
		return nil
	}
	var out []netip.Prefix
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		ip, err := netip.ParseAddr(part)
		if err != nil {
			l.errs = append(l.errs, fmt.Errorf("%s%s: %q is not a CIDR range or an IP address", prefix, name, part))
			continue
		}
		out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
	}
	return out
}

func (l *loader) duration(name string, def time.Duration) time.Duration {
	v, ok := l.raw(name)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s%s: %w", prefix, name, err))
		return def
	}
	return d
}

// WhatsmeowDatabaseURL returns the database URL with search_path set to the
// whatsmeow schema. The whatsmeow store uses its own connection pool.
func (c *Config) WhatsmeowDatabaseURL() (string, error) {
	u, err := url.Parse(c.DatabaseURL)
	if err != nil {
		return "", fmt.Errorf("parse database url: %w", err)
	}
	q := u.Query()
	q.Set("search_path", "whatsmeow")
	u.RawQuery = q.Encode()
	return u.String(), nil
}
