package common

import (
	"fmt"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3/log"
	"github.com/joho/godotenv"
	"gorm.io/gorm/logger"
)

type Env struct {
	APP_ENV                         string
	LOG_LEVEL                       string
	AUTH_ALLOW_REGISTER             bool
	SECRET_KEY                      string
	ACCESS_TOKEN_DURATION_MINUTES   time.Duration
	REFRESH_TOKEN_DURATION_DAYS     time.Duration
	REFRESH_TOKEN_MAX_LIFETIME_DAYS time.Duration
	// PERMISSION_VERSION_TTL_SECONDS is how long each instance trusts the permission
	// version it read last; a permission change reaches every instance within it.
	PERMISSION_VERSION_TTL_SECONDS time.Duration
	// SUDO_DURATION_MINUTES is how long a password confirmation (POST
	// /v1/auth/sudo) covers sensitive actions.
	SUDO_DURATION_MINUTES            time.Duration
	DB_HOST                          string
	DB_PORT                          string
	DB_USER                          string
	DB_PASSWORD                      string
	DB_NAME                          string
	DB_SSL_MODE                      string
	DB_TIME_ZONE                     string
	DB_MAX_OPEN_CONNS                int
	DB_MAX_IDLE_CONNS                int
	DB_CONN_MAX_LIFETIME_MINUTES     int
	DB_STATEMENT_TIMEOUT_SECONDS     int
	HTTP_READ_TIMEOUT_SECONDS        int
	HTTP_WRITE_TIMEOUT_SECONDS       int
	HTTP_IDLE_TIMEOUT_SECONDS        int
	REQUEST_TIMEOUT_SECONDS          int
	METRICS_PORT                     string
	BIND_ADDRESS                     string
	BIND_PORT                        string
	DB_ERROR_LEVEL                   logger.LogLevel
	CENTRIFUGO_API_URL               string
	CENTRIFUGO_API_KEY               string
	CENTRIFUGO_TOKEN_HMAC_SECRET_KEY string
	MAIL_PROVIDER                    string
	MAIL_FROM                        string
	SMTP_HOST                        string
	SMTP_PORT                        string
	SMTP_USERNAME                    string
	SMTP_PASSWORD                    string
	SMTP_TLS                         string
	FRONTEND_URL                     string
	EMAIL_VERIFY_TOKEN_HOURS         time.Duration
	PASSWORD_RESET_TOKEN_MINUTES     time.Duration
	REDIS_HOST                       string
	REDIS_PORT                       string
	REDIS_PASSWORD                   string
	REDIS_DB                         int
	CORS_ALLOW_ORIGINS               []string
	CORS_ALLOW_METHODS               []string
	CORS_ALLOW_HEADERS               []string
	TRUSTED_PROXY_HEADER             string
	TRUSTED_PROXIES                  []string
	CACHE_PROVIDER                   string
	S3_ENDPOINT                      string
	// S3_PUBLIC_ENDPOINT is the storage address presigned URLs use, when browsers
	// reach the storage at another address than the API (empty: S3_ENDPOINT).
	S3_PUBLIC_ENDPOINT        string
	S3_REGION                 string
	S3_ACCESS_KEY             string
	S3_SECRET_KEY             string
	S3_BUCKET                 string
	S3_USE_PATH_STYLE         bool
	S3_PRESIGN_EXPIRY_MINUTES time.Duration
	// AUDIT_RETENTION_DAYS is how long audit log entries are kept; 0 keeps them
	// all. cmd/api refuses values outside 0..MaxAuditRetentionDays.
	AUDIT_RETENTION_DAYS int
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
		APP_ENV:                          getenv("APP_ENV", "production"),
		LOG_LEVEL:                        getenv("LOG_LEVEL", "info"),
		AUTH_ALLOW_REGISTER:              p.boolean("AUTH_ALLOW_REGISTER", false),
		SECRET_KEY:                       os.Getenv("SECRET_KEY"),
		ACCESS_TOKEN_DURATION_MINUTES:    time.Duration(p.atoi("ACCESS_TOKEN_DURATION_MINUTES", "15")),
		REFRESH_TOKEN_DURATION_DAYS:      time.Duration(p.atoi("REFRESH_TOKEN_DURATION_DAYS", "2")),
		REFRESH_TOKEN_MAX_LIFETIME_DAYS:  time.Duration(p.atoi("REFRESH_TOKEN_MAX_LIFETIME_DAYS", "30")),
		PERMISSION_VERSION_TTL_SECONDS:   time.Duration(p.atoi("PERMISSION_VERSION_TTL_SECONDS", "5")),
		SUDO_DURATION_MINUTES:            time.Duration(p.atoi("SUDO_DURATION_MINUTES", "15")),
		DB_HOST:                          getenv("DB_HOST", "localhost"),
		DB_PORT:                          getenv("DB_PORT", "5432"),
		DB_USER:                          getenv("DB_USER", "postgres"),
		DB_PASSWORD:                      getenv("DB_PASSWORD", "postgres"),
		DB_NAME:                          getenv("DB_NAME", "template_backend"),
		DB_SSL_MODE:                      getenv("DB_SSL_MODE", "disable"),
		DB_TIME_ZONE:                     getenv("DB_TIME_ZONE", "Asia/Jakarta"),
		DB_MAX_OPEN_CONNS:                p.atoi("DB_MAX_OPEN_CONNS", "25"),
		DB_MAX_IDLE_CONNS:                p.atoi("DB_MAX_IDLE_CONNS", "25"),
		DB_CONN_MAX_LIFETIME_MINUTES:     p.atoi("DB_CONN_MAX_LIFETIME_MINUTES", "30"),
		DB_STATEMENT_TIMEOUT_SECONDS:     p.atoi("DB_STATEMENT_TIMEOUT_SECONDS", "30"),
		HTTP_READ_TIMEOUT_SECONDS:        p.atoi("HTTP_READ_TIMEOUT_SECONDS", "15"),
		HTTP_WRITE_TIMEOUT_SECONDS:       p.atoi("HTTP_WRITE_TIMEOUT_SECONDS", "30"),
		HTTP_IDLE_TIMEOUT_SECONDS:        p.atoi("HTTP_IDLE_TIMEOUT_SECONDS", "120"),
		REQUEST_TIMEOUT_SECONDS:          p.atoi("REQUEST_TIMEOUT_SECONDS", writeTimeout),
		METRICS_PORT:                     metricsPort(),
		BIND_ADDRESS:                     getenv("BIND_ADDRESS", "0.0.0.0"),
		BIND_PORT:                        getenv("BIND_PORT", "8080"),
		DB_ERROR_LEVEL:                   getDBErrorLevel(getenv("DB_ERROR_LEVEL", "SILENT")),
		CENTRIFUGO_API_URL:               getenv("CENTRIFUGO_API_URL", "http://localhost:9000/api"),
		CENTRIFUGO_API_KEY:               getenv("CENTRIFUGO_API_KEY", ""),
		CENTRIFUGO_TOKEN_HMAC_SECRET_KEY: getenv("CENTRIFUGO_TOKEN_HMAC_SECRET_KEY", ""),
		MAIL_PROVIDER:                    getenv("MAIL_PROVIDER", "log"),
		MAIL_FROM:                        getenv("MAIL_FROM", ""),
		SMTP_HOST:                        getenv("SMTP_HOST", ""),
		SMTP_PORT:                        getenv("SMTP_PORT", "587"),
		SMTP_USERNAME:                    getenv("SMTP_USERNAME", ""),
		SMTP_PASSWORD:                    getenv("SMTP_PASSWORD", ""),
		SMTP_TLS:                         getenv("SMTP_TLS", ""),
		FRONTEND_URL:                     getenv("FRONTEND_URL", ""),
		EMAIL_VERIFY_TOKEN_HOURS:         time.Duration(p.atoi("EMAIL_VERIFY_TOKEN_HOURS", "72")),
		PASSWORD_RESET_TOKEN_MINUTES:     time.Duration(p.atoi("PASSWORD_RESET_TOKEN_MINUTES", "60")),
		REDIS_HOST:                       getenv("REDIS_HOST", "localhost"),
		REDIS_PORT:                       getenv("REDIS_PORT", "6379"),
		REDIS_PASSWORD:                   getenv("REDIS_PASSWORD", ""),
		REDIS_DB:                         p.atoi("REDIS_DB", "0"),
		CORS_ALLOW_ORIGINS:               splitList(getenv("CORS_ALLOW_ORIGINS", "*")),
		CORS_ALLOW_METHODS:               splitList(getenv("CORS_ALLOW_METHODS", "GET,POST,PUT,DELETE,OPTIONS")),
		CORS_ALLOW_HEADERS:               splitList(getenv("CORS_ALLOW_HEADERS", "Origin,Content-Type,Accept,Authorization")),
		TRUSTED_PROXY_HEADER:             getenv("TRUSTED_PROXY_HEADER", ""),
		TRUSTED_PROXIES:                  splitList(getenv("TRUSTED_PROXIES", "")),
		CACHE_PROVIDER:                   getenv("CACHE_PROVIDER", "memory"),
		S3_ENDPOINT:                      getenv("S3_ENDPOINT", ""),
		S3_PUBLIC_ENDPOINT:               getenv("S3_PUBLIC_ENDPOINT", ""),
		S3_REGION:                        getenv("S3_REGION", "us-east-1"),
		S3_ACCESS_KEY:                    getenv("S3_ACCESS_KEY", ""),
		S3_SECRET_KEY:                    getenv("S3_SECRET_KEY", ""),
		S3_BUCKET:                        getenv("S3_BUCKET", ""),
		S3_USE_PATH_STYLE:                p.boolean("S3_USE_PATH_STYLE", true),
		S3_PRESIGN_EXPIRY_MINUTES:        time.Duration(p.atoi("S3_PRESIGN_EXPIRY_MINUTES", "15")),
		AUDIT_RETENTION_DAYS:             p.atoi("AUDIT_RETENTION_DAYS", "365"),
	}
	return p.err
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

// boolean returns the value of key as strconv.ParseBool reads it, in any case:
// true, false, 1, 0, t, or f. An empty value gives fallback. Anything else is an
// error, so a value such as "yes" or "on" is not silently read as false.
func (p *envParser) boolean(key string, fallback bool) bool {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	b, err := strconv.ParseBool(strings.ToLower(value))
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("%s must be true or false (got %q)", key, value)
	}
	return b
}

// minSecretKeyLength is the shortest SECRET_KEY accepted for signing JWTs (HS256).
const minSecretKeyLength = 32

// weakSecretKeys are values that are public (old fallback, .env.example, old
// Centrifugo example config) and must never be used as keys.
var weakSecretKeys = []string{"secret", "your-secret-key-here", "CENTRIFUGO_API_KEY", "CENTRIFUGO_TOKEN_HMAC_SECRET_KEY"}

// ValidateSecretKey returns an error when the key in env var name is missing, too
// short, or a publicly known placeholder. Anyone who knows SECRET_KEY can mint admin
// tokens, and anyone who knows CENTRIFUGO_TOKEN_HMAC_SECRET_KEY can connect to
// Centrifugo as any user.
func ValidateSecretKey(name, key string) error {
	if key == "" {
		return fmt.Errorf("%s is not set; generate one with: openssl rand -base64 48", name)
	}
	if slices.Contains(weakSecretKeys, key) {
		return fmt.Errorf("%s uses a public placeholder value; generate a new one with: openssl rand -base64 48", name)
	}
	if len(key) < minSecretKeyLength {
		return fmt.Errorf("%s must be at least %d characters (got %d); generate one with: openssl rand -base64 48", name, minSecretKeyLength, len(key))
	}
	return nil
}

// MaxAuditRetentionDays (100 years) is the longest AUDIT_RETENTION_DAYS accepted.
// It keeps the cutoff far from the limits of time arithmetic: past about 106,751
// days a time.Duration overflows and the cutoff would land in the future, so the
// cleanup would delete every entry.
const MaxAuditRetentionDays = 36500

// ValidateAuditRetentionDays returns an error unless days is 0 (keep every audit
// log entry) or 1 to MaxAuditRetentionDays.
func ValidateAuditRetentionDays(days int) error {
	if days < 0 || days > MaxAuditRetentionDays {
		return fmt.Errorf("AUDIT_RETENTION_DAYS must be 0 (keep every audit log entry) or 1 to %d days (got %d)", MaxAuditRetentionDays, days)
	}
	return nil
}

// MaxPresignExpiryMinutes (24 hours) is the longest S3_PRESIGN_EXPIRY_MINUTES
// accepted, and cmd/api's uploads cleanup removes an upload that is still pending
// after this long. One constant for both, so a presigned URL never outlives its
// upload: a URL valid for longer could store an object after the cleanup removed
// the record, and nothing would ever delete that object.
const MaxPresignExpiryMinutes = 24 * 60

// ValidateDurations returns an error for a token, sudo, or presign lifetime in env
// that cannot work. With zero or less, access tokens and sessions expire as soon
// as they are issued, a password confirmation covers nothing, and presigned URLs
// are expired when the browser opens them. The token and sudo lifetimes are
// multiplied by their unit into a time.Duration, which wraps around past
// math.MaxInt64 nanoseconds (about 292 years), so larger values are refused too.
func ValidateDurations(env Env) error {
	for _, d := range []struct {
		name        string
		value, unit time.Duration
	}{
		{"ACCESS_TOKEN_DURATION_MINUTES", env.ACCESS_TOKEN_DURATION_MINUTES, time.Minute},
		{"REFRESH_TOKEN_DURATION_DAYS", env.REFRESH_TOKEN_DURATION_DAYS, 24 * time.Hour},
		{"REFRESH_TOKEN_MAX_LIFETIME_DAYS", env.REFRESH_TOKEN_MAX_LIFETIME_DAYS, 24 * time.Hour},
		{"SUDO_DURATION_MINUTES", env.SUDO_DURATION_MINUTES, time.Minute},
	} {
		if d.value <= 0 {
			return fmt.Errorf("%s must be more than 0 (got %d)", d.name, d.value)
		}
		if limit := math.MaxInt64 / d.unit; d.value > limit {
			return fmt.Errorf("%s must be at most %d, or the duration overflows (got %d)", d.name, limit, d.value)
		}
	}
	if presign := env.S3_PRESIGN_EXPIRY_MINUTES; presign <= 0 || presign > MaxPresignExpiryMinutes {
		return fmt.Errorf("S3_PRESIGN_EXPIRY_MINUTES must be 1 to %d (24 hours), the age at which the uploads cleanup removes a pending upload (got %d)", MaxPresignExpiryMinutes, presign)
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
