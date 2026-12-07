package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func base() map[string]string {
	return map[string]string{
		"WABKP_DATABASE_URL":         "postgres://u:p@localhost:5432/db?sslmode=disable",
		"WABKP_S3_ENDPOINT":          "http://localhost:3900",
		"WABKP_S3_ACCESS_KEY_ID":     "key",
		"WABKP_S3_SECRET_ACCESS_KEY": "secret",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := load(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8080" || !c.S3PathStyle || !c.CookieSecure || c.S3Bucket != "wabkp" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if c.SessionTTL != 720*time.Hour || c.HistoryRequestInterval != 15*time.Second {
		t.Errorf("unexpected durations: %+v", c)
	}
}

func TestLoadMissingRequired(t *testing.T) {
	_, err := load(env(map[string]string{}))
	if err == nil {
		t.Fatal("want error")
	}
	for _, name := range []string{"DATABASE_URL", "S3_ENDPOINT", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY"} {
		if !strings.Contains(err.Error(), "WABKP_"+name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestLoadFileVariant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := base()
	delete(m, "WABKP_S3_SECRET_ACCESS_KEY")
	m["WABKP_S3_SECRET_ACCESS_KEY_FILE"] = path
	c, err := load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.S3SecretAccessKey != "from-file" {
		t.Errorf("got %q", c.S3SecretAccessKey)
	}
}

func TestLoadInvalidValues(t *testing.T) {
	m := base()
	m["WABKP_COOKIE_SECURE"] = "maybe"
	m["WABKP_SESSION_TTL"] = "soon"
	if _, err := load(env(m)); err == nil {
		t.Fatal("want error")
	}
}

func TestWhatsmeowDatabaseURL(t *testing.T) {
	c, err := load(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.WhatsmeowDatabaseURL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "search_path=whatsmeow") || !strings.Contains(got, "sslmode=disable") {
		t.Errorf("got %q", got)
	}
}

func TestLoadTrustedProxiesAndShutdown(t *testing.T) {
	m := base()
	m["WABKP_TRUSTED_PROXIES"] = "10.0.0.0/8, 192.168.1.5 ,fd00::/8"
	m["WABKP_SHUTDOWN_TIMEOUT"] = "45s"
	c, err := load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.TrustedProxies) != 3 || c.TrustedProxies[1].String() != "192.168.1.5/32" {
		t.Errorf("trusted proxies = %v", c.TrustedProxies)
	}
	if c.ShutdownTimeout != 45*time.Second {
		t.Errorf("shutdown timeout = %v", c.ShutdownTimeout)
	}
	if d, _ := load(env(base())); d.ShutdownTimeout != 30*time.Second || len(d.TrustedProxies) != 0 {
		t.Errorf("defaults = %v, %v", d.ShutdownTimeout, d.TrustedProxies)
	}
	m["WABKP_TRUSTED_PROXIES"] = "not-an-ip"
	if _, err := load(env(m)); err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
		t.Errorf("err = %v", err)
	}
}

// TestReadmeListsEveryVariable keeps the table in the root README in sync with
// the loader: every variable that load reads must be in the table, and the
// table must not have other WABKP_ variables.
func TestReadmeListsEveryVariable(t *testing.T) {
	read := map[string]bool{}
	_, _ = load(func(k string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), "_FILE")
		read[name] = true
		return ""
	})
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "| `WABKP_"); ok {
			documented[strings.SplitN(rest, "`", 2)[0]] = true
		}
	}
	for name := range read {
		if !documented[name] {
			t.Errorf("WABKP_%s is read by the config package but is not in the README table", name)
		}
	}
	for name := range documented {
		if !read[name] {
			t.Errorf("WABKP_%s is in the README table but the config package does not read it", name)
		}
	}
}
