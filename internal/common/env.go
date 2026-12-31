package common

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3/log"
	"github.com/joho/godotenv"
	"gorm.io/gorm/logger"
)

type Env struct {
	APP_ENV   string
	LOG_LEVEL string
	// PUBLIC_URL is the address of the web app and the API, such as
	// https://jentera.example.com, without a path.
	PUBLIC_URL string
	SECRET_KEY string
	// JENTERA_NAME tells this Jentera apart on servers that several share. Empty means
	// the host of PUBLIC_URL.
	JENTERA_NAME string
	// APPS_URL is where people download the desktop and Android apps. Empty: not shown.
	APPS_URL string
	// OIDC_* is the login provider. OIDC_RESOURCE is the API identifier that carries
	// Jentera's permissions there; empty means PUBLIC_URL.
	OIDC_ISSUER        string
	OIDC_CLIENT_ID     string
	OIDC_CLIENT_SECRET string
	OIDC_RESOURCE      string
	OIDC_ACR_BASIC     string
	OIDC_ACR_MFA       string
	// PERMISSION_CHECK_MINUTES is how often a login's permissions are read again.
	PERMISSION_CHECK_MINUTES int
	LOGIN_MAX_DAYS           int
	// AGENT_DIR holds install.sh, versi, and the jentera-sudo programs.
	AGENT_DIR                    string
	SESSION_MAX_PER_SERVER       int
	DB_HOST                      string
	DB_PORT                      string
	DB_USER                      string
	DB_PASSWORD                  string
	DB_NAME                      string
	DB_SSL_MODE                  string
	DB_TIME_ZONE                 string
	DB_MAX_OPEN_CONNS            int
	DB_MAX_IDLE_CONNS            int
	DB_CONN_MAX_LIFETIME_MINUTES int
	DB_STATEMENT_TIMEOUT_SECONDS int
	HTTP_READ_TIMEOUT_SECONDS    int
	HTTP_WRITE_TIMEOUT_SECONDS   int
	HTTP_IDLE_TIMEOUT_SECONDS    int
	REQUEST_TIMEOUT_SECONDS      int
	METRICS_PORT                 string
	BIND_ADDRESS                 string
	BIND_PORT                    string
	DB_ERROR_LEVEL               logger.LogLevel
	REDIS_HOST                   string
	REDIS_PORT                   string
	REDIS_PASSWORD               string
	REDIS_DB                     int
	TRUSTED_PROXY_HEADER         string
	TRUSTED_PROXIES              []string
	CACHE_PROVIDER               string
	// AUDIT_RETENTION_DAYS is how long audit log entries are kept; 0 keeps them
	// all. cmd/api refuses values outside 0..MaxAuditRetentionDays.
	AUDIT_RETENTION_DAYS int
	// AUDIT_DETAIL_DAYS is how long the entries of what an AI does all the time are
	// kept, such as every call of an MCP; 0 keeps them as long as the others.
	AUDIT_DETAIL_DAYS int
}

var ENV Env

// EnvInit reads the settings into ENV, from the environment and a .env file. It
// returns an error, naming the variable, for a value that does not parse.
func EnvInit() error {
	err := godotenv.Load()
	if err != nil {
		log.Info(".env file not found, reading from environment")
	}

	var p envParser
	// REQUEST_TIMEOUT_SECONDS defaults to the write timeout.
	writeTimeout := getenv("HTTP_WRITE_TIMEOUT_SECONDS", "30")
	ENV = Env{
		APP_ENV:                      getenv("APP_ENV", "production"),
		LOG_LEVEL:                    getenv("LOG_LEVEL", "info"),
		PUBLIC_URL:                   strings.TrimSuffix(os.Getenv("PUBLIC_URL"), "/"),
		SECRET_KEY:                   os.Getenv("SECRET_KEY"),
		JENTERA_NAME:                 getenv("JENTERA_NAME", hostName(os.Getenv("PUBLIC_URL"))),
		APPS_URL:                     os.Getenv("APPS_URL"),
		OIDC_ISSUER:                  os.Getenv("OIDC_ISSUER"),
		OIDC_CLIENT_ID:               os.Getenv("OIDC_CLIENT_ID"),
		OIDC_CLIENT_SECRET:           os.Getenv("OIDC_CLIENT_SECRET"),
		OIDC_RESOURCE:                getenv("OIDC_RESOURCE", strings.TrimSuffix(os.Getenv("PUBLIC_URL"), "/")),
		OIDC_ACR_BASIC:               getenv("OIDC_ACR_BASIC", "urn:logto:acr:1fa"),
		OIDC_ACR_MFA:                 getenv("OIDC_ACR_MFA", "urn:logto:acr:mfa"),
		PERMISSION_CHECK_MINUTES:     p.atoi("PERMISSION_CHECK_MINUTES", "15"),
		LOGIN_MAX_DAYS:               p.atoi("LOGIN_MAX_DAYS", "7"),
		AGENT_DIR:                    getenv("AGENT_DIR", "agent"),
		SESSION_MAX_PER_SERVER:       p.atoi("SESSION_MAX_PER_SERVER", "20"),
		DB_HOST:                      getenv("DB_HOST", "localhost"),
		DB_PORT:                      getenv("DB_PORT", "5432"),
		DB_USER:                      getenv("DB_USER", "postgres"),
		DB_PASSWORD:                  getenv("DB_PASSWORD", "postgres"),
		DB_NAME:                      getenv("DB_NAME", "jentera"),
		DB_SSL_MODE:                  getenv("DB_SSL_MODE", "disable"),
		DB_TIME_ZONE:                 getenv("DB_TIME_ZONE", "Asia/Jakarta"),
		DB_MAX_OPEN_CONNS:            p.atoi("DB_MAX_OPEN_CONNS", "25"),
		DB_MAX_IDLE_CONNS:            p.atoi("DB_MAX_IDLE_CONNS", "25"),
		DB_CONN_MAX_LIFETIME_MINUTES: p.atoi("DB_CONN_MAX_LIFETIME_MINUTES", "30"),
		DB_STATEMENT_TIMEOUT_SECONDS: p.atoi("DB_STATEMENT_TIMEOUT_SECONDS", "30"),
		HTTP_READ_TIMEOUT_SECONDS:    p.atoi("HTTP_READ_TIMEOUT_SECONDS", "15"),
		HTTP_WRITE_TIMEOUT_SECONDS:   p.atoi("HTTP_WRITE_TIMEOUT_SECONDS", "30"),
		HTTP_IDLE_TIMEOUT_SECONDS:    p.atoi("HTTP_IDLE_TIMEOUT_SECONDS", "120"),
		REQUEST_TIMEOUT_SECONDS:      p.atoi("REQUEST_TIMEOUT_SECONDS", writeTimeout),
		METRICS_PORT:                 metricsPort(),
		BIND_ADDRESS:                 getenv("BIND_ADDRESS", "0.0.0.0"),
		BIND_PORT:                    getenv("BIND_PORT", "8080"),
		DB_ERROR_LEVEL:               getDBErrorLevel(getenv("DB_ERROR_LEVEL", "SILENT")),
		REDIS_HOST:                   getenv("REDIS_HOST", "localhost"),
		REDIS_PORT:                   getenv("REDIS_PORT", "6379"),
		REDIS_PASSWORD:               getenv("REDIS_PASSWORD", ""),
		REDIS_DB:                     p.atoi("REDIS_DB", "0"),
		TRUSTED_PROXY_HEADER:         getenv("TRUSTED_PROXY_HEADER", ""),
		TRUSTED_PROXIES:              splitList(getenv("TRUSTED_PROXIES", "")),
		CACHE_PROVIDER:               getenv("CACHE_PROVIDER", "memory"),
		AUDIT_RETENTION_DAYS:         p.atoi("AUDIT_RETENTION_DAYS", "365"),
		AUDIT_DETAIL_DAYS:            p.atoi("AUDIT_DETAIL_DAYS", "30"),
	}
	return p.err
}

// jenteraName is what the install script accepts.
var jenteraName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

// hostName returns the host of address, cut to a valid JENTERA_NAME, or "Jentera".
func hostName(address string) string {
	if u, err := url.Parse(address); err == nil {
		host := u.Hostname()
		if host = host[:min(len(host), 40)]; jenteraName.MatchString(host) {
			return host
		}
	}
	return "Jentera"
}

// envParser reads typed env values and keeps the first error, so EnvInit can stop
// the start with the name of the variable that is wrong.
type envParser struct{ err error }

// atoi returns the value of key as an int; an empty value gives fallback.
func (p *envParser) atoi(key, fallback string) int {
	value := getenv(key, fallback)
	n, err := strconv.Atoi(value)
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("%s must be a whole number (got %q)", key, value)
	}
	return n
}

// minSecretKeyLength is the shortest SECRET_KEY accepted.
const minSecretKeyLength = 32

// ValidateSecretKey returns an error when the key in env var name is missing or too
// short. SECRET_KEY encrypts the SSH keys of every server.
func ValidateSecretKey(name, key string) error {
	if key == "" {
		return fmt.Errorf("%s is not set; generate one with: openssl rand -base64 48", name)
	}
	if len(key) < minSecretKeyLength {
		return fmt.Errorf("%s must be at least %d characters (got %d); generate one with: openssl rand -base64 48", name, minSecretKeyLength, len(key))
	}
	return nil
}

// MaxAuditRetentionDays (100 years) is the longest AUDIT_RETENTION_DAYS and
// AUDIT_DETAIL_DAYS accepted.
// It keeps the cutoff far from the limits of time arithmetic: past about 106,751
// days a time.Duration overflows and the cutoff would land in the future, so the
// cleanup would delete every entry.
const MaxAuditRetentionDays = 36500

// ValidateAuditDays returns an error unless days is 0 (keep every audit log entry)
// or 1 to MaxAuditRetentionDays. name is the variable that holds it.
func ValidateAuditDays(name string, days int) error {
	if days < 0 || days > MaxAuditRetentionDays {
		return fmt.Errorf("%s must be 0 (keep every audit log entry) or 1 to %d days (got %d)", name, MaxAuditRetentionDays, days)
	}
	return nil
}

// ValidateLogin returns an error for login settings that cannot work: PUBLIC_URL must
// be an origin (https outside development) and the OIDC_* settings must be set.
func ValidateLogin(env Env) error {
	u, err := url.Parse(env.PUBLIC_URL)
	if err != nil || u.Host == "" || u.User != nil || env.PUBLIC_URL != u.Scheme+"://"+u.Host {
		return fmt.Errorf("PUBLIC_URL must be an address without a path, such as https://jentera.example.com (got %q)", env.PUBLIC_URL)
	}
	// It ends up inside a shell script and a command that users copy.
	if strings.ContainsAny(u.Host, "'\"`$\\;&|<>() ") {
		return fmt.Errorf("PUBLIC_URL has characters that no host name has (got %q)", env.PUBLIC_URL)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || env.APP_ENV != "development") {
		return fmt.Errorf("PUBLIC_URL must use https outside APP_ENV=development (got %q)", env.PUBLIC_URL)
	}
	if !jenteraName.MatchString(env.JENTERA_NAME) {
		return fmt.Errorf("JENTERA_NAME must be at most 40 letters, digits, spaces, or . _ - and start with a letter or digit (got %q)", env.JENTERA_NAME)
	}
	if env.APPS_URL != "" {
		if u, err := url.Parse(env.APPS_URL); err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("APPS_URL must be an https address (got %q)", env.APPS_URL)
		}
	}
	for _, v := range []struct{ name, value string }{
		{"OIDC_ISSUER", env.OIDC_ISSUER}, {"OIDC_CLIENT_ID", env.OIDC_CLIENT_ID}, {"OIDC_CLIENT_SECRET", env.OIDC_CLIENT_SECRET},
	} {
		if v.value == "" {
			return fmt.Errorf("%s is not set; see \"Login\" in README.md", v.name)
		}
	}
	for _, v := range []struct {
		name       string
		value, max int
	}{
		{"PERMISSION_CHECK_MINUTES", env.PERMISSION_CHECK_MINUTES, 24 * 60},
		{"LOGIN_MAX_DAYS", env.LOGIN_MAX_DAYS, 365},
		{"SESSION_MAX_PER_SERVER", env.SESSION_MAX_PER_SERVER, 1000},
	} {
		if v.value < 1 || v.value > v.max {
			return fmt.Errorf("%s must be 1 to %d (got %d)", v.name, v.max, v.value)
		}
	}
	return nil
}

// ValidateCacheProvider returns an error unless provider is "memory" or "redis".
// A misspelt value such as "Redis" must not fall back to the memory cache: with
// several replicas, rate limits and lockouts would then count per replica.
func ValidateCacheProvider(provider string) error {
	if provider != "memory" && provider != "redis" {
		return fmt.Errorf("CACHE_PROVIDER must be memory or redis (got %q)", provider)
	}
	return nil
}

// ValidateTrustedProxies returns an error for a TRUSTED_PROXIES entry that is
// neither an IP address nor a CIDR range, parsed the way Fiber parses them. Fiber
// only logs a warning for such an entry and does not trust it, so with a host name
// (a Docker service name such as "traefik") every client would get the proxy's IP
// and share one rate limit.
func ValidateTrustedProxies(proxies []string) error {
	for _, proxy := range proxies {
		if _, _, err := net.ParseCIDR(proxy); err != nil && net.ParseIP(proxy) == nil {
			return fmt.Errorf("TRUSTED_PROXIES must list IP addresses or CIDR ranges, such as 10.0.0.5 or 172.16.0.0/12 (got %q); host names do not work", proxy)
		}
	}
	return nil
}

// IsDevelopment reports whether APP_ENV=development. Anything else, including an
// unset value, is treated as production so internal details stay hidden by default.
func IsDevelopment() bool {
	return ENV.APP_ENV == "development"
}

// splitList splits a comma-separated env value, trimming spaces and dropping empties.
func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// metricsPort returns METRICS_PORT, 2112 when it is not in the environment at all,
// and "" (metrics off) when it is set to an empty value.
func metricsPort() string {
	if port, ok := os.LookupEnv("METRICS_PORT"); ok {
		return port
	}
	return "2112"
}

func getenv(key, fallback string) string {
	value := os.Getenv(key)
	if len(value) == 0 {
		return fallback
	}
	return value
}

func getDBErrorLevel(errorLevel string) logger.LogLevel {
	switch errorLevel {
	case "SILENT":
		return logger.Silent
	case "ERROR":
		return logger.Error
	case "WARN":
		return logger.Warn
	case "INFO":
		return logger.Info
	default:
		return logger.Warn
	}
}
