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

	if err := ValidateSecretKey("CENTRIFUGO_TOKEN_HMAC_SECRET_KEY", "CENTRIFUGO_TOKEN_HMAC_SECRET_KEY"); err == nil {
		t.Error("old Centrifugo config placeholder accepted")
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

// Zero or less used to start without a word: tokens and sessions expired at once,
// sudo covered nothing, and presigned URLs were expired. Values so large that the
// router's multiplication by a minute or a day overflows wrapped around, and
// presigned URLs could outlive the 24-hour uploads cleanup.
func TestValidateDurations(t *testing.T) {
	const (
		maxMinutes = 153722867 // minutes in math.MaxInt64 nanoseconds
		maxDays    = 106751    // days in math.MaxInt64 nanoseconds
	)
	valid := Env{
		ACCESS_TOKEN_DURATION_MINUTES:   15,
		REFRESH_TOKEN_DURATION_DAYS:     2,
		REFRESH_TOKEN_MAX_LIFETIME_DAYS: 30,
		SUDO_DURATION_MINUTES:           15,
		S3_PRESIGN_EXPIRY_MINUTES:       15,
	}
	if err := ValidateDurations(valid); err != nil {
		t.Fatalf("defaults refused: %v", err)
	}
	for _, tc := range []struct {
		name    string
		set     func(*Env)
		wantErr bool
	}{
		{"ACCESS_TOKEN_DURATION_MINUTES", func(e *Env) { e.ACCESS_TOKEN_DURATION_MINUTES = 0 }, true},
		{"ACCESS_TOKEN_DURATION_MINUTES", func(e *Env) { e.ACCESS_TOKEN_DURATION_MINUTES = maxMinutes }, false},
		{"ACCESS_TOKEN_DURATION_MINUTES", func(e *Env) { e.ACCESS_TOKEN_DURATION_MINUTES = maxMinutes + 1 }, true},
		{"REFRESH_TOKEN_DURATION_DAYS", func(e *Env) { e.REFRESH_TOKEN_DURATION_DAYS = -1 }, true},
		{"REFRESH_TOKEN_DURATION_DAYS", func(e *Env) { e.REFRESH_TOKEN_DURATION_DAYS = maxDays }, false},
		{"REFRESH_TOKEN_DURATION_DAYS", func(e *Env) { e.REFRESH_TOKEN_DURATION_DAYS = maxDays + 1 }, true},
		{"REFRESH_TOKEN_MAX_LIFETIME_DAYS", func(e *Env) { e.REFRESH_TOKEN_MAX_LIFETIME_DAYS = 0 }, true},
		{"REFRESH_TOKEN_MAX_LIFETIME_DAYS", func(e *Env) { e.REFRESH_TOKEN_MAX_LIFETIME_DAYS = maxDays }, false},
		{"REFRESH_TOKEN_MAX_LIFETIME_DAYS", func(e *Env) { e.REFRESH_TOKEN_MAX_LIFETIME_DAYS = maxDays + 1 }, true},
		{"SUDO_DURATION_MINUTES", func(e *Env) { e.SUDO_DURATION_MINUTES = 0 }, true},
		{"SUDO_DURATION_MINUTES", func(e *Env) { e.SUDO_DURATION_MINUTES = maxMinutes }, false},
		{"SUDO_DURATION_MINUTES", func(e *Env) { e.SUDO_DURATION_MINUTES = maxMinutes + 1 }, true},
		{"S3_PRESIGN_EXPIRY_MINUTES", func(e *Env) { e.S3_PRESIGN_EXPIRY_MINUTES = 0 }, true},
		{"S3_PRESIGN_EXPIRY_MINUTES", func(e *Env) { e.S3_PRESIGN_EXPIRY_MINUTES = 24 * 60 }, false},
		{"S3_PRESIGN_EXPIRY_MINUTES", func(e *Env) { e.S3_PRESIGN_EXPIRY_MINUTES = 24*60 + 1 }, true},
	} {
		env := valid
		tc.set(&env)
		err := ValidateDurations(env)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: error = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
		if err != nil && !strings.HasPrefix(err.Error(), tc.name+" ") {
			t.Errorf("%s: error %q does not name the env var", tc.name, err)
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

// Only the exact "true" used to count, so AUTH_ALLOW_REGISTER=TRUE or 1 left
// registration off and S3_USE_PATH_STYLE=no meant false, both without a word.
func TestEnvInitParsesBooleans(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		want       bool
		wantErr    bool
	}{
		{"AUTH_ALLOW_REGISTER", "", false, false}, // default
		{"AUTH_ALLOW_REGISTER", "true", true, false},
		{"AUTH_ALLOW_REGISTER", "TRUE", true, false},
		{"AUTH_ALLOW_REGISTER", "tRuE", true, false},
		{"AUTH_ALLOW_REGISTER", "1", true, false},
		{"AUTH_ALLOW_REGISTER", "t", true, false},
		{"AUTH_ALLOW_REGISTER", "yes", false, true},
		{"AUTH_ALLOW_REGISTER", "true ", false, true},
		{"S3_USE_PATH_STYLE", "", true, false}, // default
		{"S3_USE_PATH_STYLE", "False", false, false},
		{"S3_USE_PATH_STYLE", "0", false, false},
		{"S3_USE_PATH_STYLE", "F", false, false},
		{"S3_USE_PATH_STYLE", "no", false, true},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			err := envInit(t, map[string]string{tc.key: tc.value})
			if tc.wantErr {
				if err == nil || !strings.HasPrefix(err.Error(), tc.key+" ") {
					t.Errorf("error = %v, want one naming the env var", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]bool{"AUTH_ALLOW_REGISTER": ENV.AUTH_ALLOW_REGISTER, "S3_USE_PATH_STYLE": ENV.S3_USE_PATH_STYLE}[tc.key]
			if got != tc.want {
				t.Errorf("read as %v, want %v", got, tc.want)
			}
		})
	}
}

// A number that did not parse used to panic with strconv's message, which does not
// say which variable holds it.
func TestEnvInitNamesAnInvalidNumber(t *testing.T) {
	for _, tc := range []struct {
		vars    map[string]string
		wantErr string // prefix; empty for no error
	}{
		{map[string]string{"DB_MAX_OPEN_CONNS": "25x"}, `DB_MAX_OPEN_CONNS must be a whole number (got "25x")`},
		{map[string]string{"ACCESS_TOKEN_DURATION_MINUTES": "15m"}, "ACCESS_TOKEN_DURATION_MINUTES "},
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
