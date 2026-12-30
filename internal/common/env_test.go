package common

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidateSecretKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     string
		wantErr bool
	}{
		{"empty", "", true},
		{"old fallback", "secret", true},
		{"env example placeholder", "your-secret-key-here", true},
		{"too short", strings.Repeat("a", 31), true},
		{"minimum length", strings.Repeat("a", 32), false},
		{"generated", "q7Hn2cV9sYk3LpWf0zR8tUeXbM4aJdG6oNi1vC5hKxPw", false},
	} {
		err := ValidateSecretKey("SECRET_KEY", tc.key)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: ValidateSecretKey(%q) error = %v, wantErr %v", tc.name, tc.key, err, tc.wantErr)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "SECRET_KEY ") {
			t.Errorf("%s: error %q does not name the env var", tc.name, err)
		}
	}
}

// Any other value used to run on the memory cache without a word, so with several
// replicas each one counted rate limits and lockouts on its own.
func TestValidateCacheProvider(t *testing.T) {
	for provider, wantErr := range map[string]bool{
		"memory": false,
		"redis":  false,
		"Redis":  true,
		"redis ": true,
		"valkey": true,
	} {
		err := ValidateCacheProvider(provider)
		if (err != nil) != wantErr {
			t.Errorf("ValidateCacheProvider(%q) error = %v, wantErr %v", provider, err, wantErr)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "CACHE_PROVIDER ") {
			t.Errorf("error %q does not name the env var", err)
		}
	}
}

// Fiber only logs a warning for an entry that is not an IP or a CIDR range and
// trusts no proxy for it, so every client got the proxy's IP and shared its rate
// limit.
func TestValidateTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		proxies []string
		wantErr bool
	}{
		{nil, false},
		{[]string{"10.0.0.5", "172.16.0.0/12", "::1", "fd00::/8"}, false},
		{[]string{"traefik"}, true}, // a Docker service name
		{[]string{"10.0.0.5", "proxy.example.com"}, true},
		{[]string{"10.0.0.0/33"}, true},
		{[]string{"10.0.0.256"}, true},
	} {
		err := ValidateTrustedProxies(tc.proxies)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidateTrustedProxies(%q) error = %v, wantErr %v", tc.proxies, err, tc.wantErr)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "TRUSTED_PROXIES ") {
			t.Errorf("error %q does not name the env var", err)
		}
	}
}

func TestValidateLogin(t *testing.T) {
	valid := Env{
		PUBLIC_URL: "https://jentera.example.com", JENTERA_NAME: "Tim Web", OIDC_ISSUER: "https://id.example.com/oidc", OIDC_CLIENT_ID: "id", OIDC_CLIENT_SECRET: "secret",
		PERMISSION_CHECK_MINUTES: 15, LOGIN_MAX_DAYS: 7, SESSION_MAX_PER_SERVER: 20,
	}
	if err := ValidateLogin(valid); err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(*Env){
		"no address":          func(e *Env) { e.PUBLIC_URL = "" },
		"path":                func(e *Env) { e.PUBLIC_URL += "/app" },
		"http":                func(e *Env) { e.PUBLIC_URL = "http://jentera.example.com" },
		"shell characters":    func(e *Env) { e.PUBLIC_URL = "https://a'$(id)'" },
		"quote in the name":   func(e *Env) { e.JENTERA_NAME = "it's" },
		"no client secret":    func(e *Env) { e.OIDC_CLIENT_SECRET = "" },
		"no permission check": func(e *Env) { e.PERMISSION_CHECK_MINUTES = 0 },
	} {
		env := valid
		set(&env)
		if ValidateLogin(env) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	valid.PUBLIC_URL, valid.APP_ENV = "http://localhost:5173", "development"
	if err := ValidateLogin(valid); err != nil {
		t.Errorf("http in development: %v", err)
	}
}

func TestHostName(t *testing.T) {
	for address, want := range map[string]string{
		"https://jentera.example.com": "jentera.example.com",
		"http://localhost:5173":       "localhost",
		"http://[::1]:8080":           "Jentera",
		"":                            "Jentera",
		"https://" + strings.Repeat("a", 60) + ".id": strings.Repeat("a", 40),
	} {
		if got := hostName(address); got != want {
			t.Errorf("hostName(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestValidateAuditRetentionDays(t *testing.T) {
	for days, wantErr := range map[int]bool{
		-1:     true,
		0:      false, // keep everything
		1:      false,
		365:    false,
		36500:  false,
		36501:  true,
		106752: true, // would overflow a time.Duration
	} {
		err := ValidateAuditRetentionDays(days)
		if (err != nil) != wantErr {
			t.Errorf("ValidateAuditRetentionDays(%d) error = %v, wantErr %v", days, err, wantErr)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "AUDIT_RETENTION_DAYS ") {
			t.Errorf("error %q does not name the env var", err)
		}
	}
}

// envInit runs EnvInit with vars set (an empty value counts as unset) and restores
// ENV when the test ends.
func envInit(t *testing.T, vars map[string]string) error {
	t.Helper()
	saved := ENV
	t.Cleanup(func() { ENV = saved })
	for key, value := range vars {
		t.Setenv(key, value)
	}
	return EnvInit()
}

func TestEnvInitNamesAnInvalidNumber(t *testing.T) {
	for _, tc := range []struct {
		vars    map[string]string
		wantErr string // prefix; empty for no error
	}{
		{map[string]string{"DB_MAX_OPEN_CONNS": "25x"}, `DB_MAX_OPEN_CONNS must be a whole number (got "25x")`},
		{map[string]string{"LOGIN_MAX_DAYS": "15m"}, "LOGIN_MAX_DAYS "},
		{map[string]string{"REDIS_DB": " 1"}, "REDIS_DB "},
		// REQUEST_TIMEOUT_SECONDS falls back to this value; the error names the
		// variable that holds it.
		{map[string]string{"HTTP_WRITE_TIMEOUT_SECONDS": "30s", "REQUEST_TIMEOUT_SECONDS": ""}, "HTTP_WRITE_TIMEOUT_SECONDS "},
		{map[string]string{"REQUEST_TIMEOUT_SECONDS": "-"}, "REQUEST_TIMEOUT_SECONDS "},
		{map[string]string{"DB_MAX_OPEN_CONNS": "", "AUDIT_RETENTION_DAYS": "0"}, ""},
	} {
		t.Run(fmt.Sprint(tc.vars), func(t *testing.T) {
			err := envInit(t, tc.vars)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if ENV.DB_MAX_OPEN_CONNS != 25 || ENV.AUDIT_RETENTION_DAYS != 0 {
					t.Errorf("DB_MAX_OPEN_CONNS = %d, AUDIT_RETENTION_DAYS = %d, want 25 (default) and 0", ENV.DB_MAX_OPEN_CONNS, ENV.AUDIT_RETENTION_DAYS)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want %q...", err, tc.wantErr)
			}
		})
	}
}

// traefikIdleConnTimeout is the default of Traefik's
// serversTransport.forwardingTimeouts.idleConnTimeout, in seconds.
const traefikIdleConnTimeout = 90

// With the old default of 60 seconds the API closed idle connections before
// Traefik (Dokploy's proxy) did, so Traefik could send a request on a connection
// that was being closed, and the client got a 502.
func TestDefaultIdleTimeoutOutlastsTheProxy(t *testing.T) {
	if err := envInit(t, map[string]string{"HTTP_IDLE_TIMEOUT_SECONDS": ""}); err != nil {
		t.Fatal(err)
	}
	if got := ENV.HTTP_IDLE_TIMEOUT_SECONDS; got <= traefikIdleConnTimeout {
		t.Errorf("default HTTP_IDLE_TIMEOUT_SECONDS = %d, want more than Traefik's %d", got, traefikIdleConnTimeout)
	}
}
