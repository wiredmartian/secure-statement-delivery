// Package config loads service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	HTTPAddr        string
	DatabaseURL     string
	JWTSigningKey   []byte
	JWTIssuer       string
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	// TrustedProxies are the CIDRs/IPs allowed to set X-Forwarded-For (e.g. the
	// VPC CIDR behind an ALB). Empty means trust none and use the socket address.
	TrustedProxies []string

	AWSRegion string
	S3Bucket  string

	BankName                 string
	StatementRetention       time.Duration
	StatementRequestsPerHour int
	WorkerConcurrency        int
}

// Load reads configuration and reports every missing or invalid value at once.
//
// For local runs it first loads dotenv files into the process environment:
// the file named by ENV_FILE, or else ./.env and ./.env.development if they
// exist (.env wins where both set a variable). Variables that are already set
// are never overridden, and missing default files are not an error, so on AWS
// (no files, variables from the task definition) this does nothing.
func Load() (Config, error) {
	if err := LoadEnvFiles(); err != nil {
		return Config{}, err
	}

	cfg := Config{
		HTTPAddr:       getenv("HTTP_ADDR", ":8080"),
		DatabaseURL:    os.Getenv("DATABASE_URL"),
		JWTSigningKey:  []byte(os.Getenv("JWT_SIGNING_KEY")),
		JWTIssuer:      getenv("JWT_ISSUER", "secure-statement-delivery"),
		TrustedProxies: splitList(os.Getenv("TRUSTED_PROXIES")),
		AWSRegion:      getenv("AWS_REGION", "eu-west-1"),
		S3Bucket:       os.Getenv("S3_BUCKET"),
		BankName:       getenv("BANK_NAME", "Secure Statement Bank"),
	}

	var problems []string
	var err error
	if cfg.AccessTokenTTL, err = duration("ACCESS_TOKEN_TTL", 15*time.Minute); err != nil {
		problems = append(problems, err.Error())
	}
	if cfg.RefreshTokenTTL, err = duration("REFRESH_TOKEN_TTL", 7*24*time.Hour); err != nil {
		problems = append(problems, err.Error())
	}
	if cfg.StatementRetention, err = duration("STATEMENT_RETENTION", 30*24*time.Hour); err != nil {
		problems = append(problems, err.Error())
	}
	if cfg.StatementRequestsPerHour, err = integer("STATEMENT_REQUESTS_PER_HOUR", 30); err != nil {
		problems = append(problems, err.Error())
	}
	if cfg.WorkerConcurrency, err = integer("WORKER_CONCURRENCY", 2); err != nil {
		problems = append(problems, err.Error())
	}
	if cfg.S3Bucket == "" {
		problems = append(problems, "S3_BUCKET is required")
	}
	if cfg.DatabaseURL == "" {
		problems = append(problems, "DATABASE_URL is required")
	}
	if len(cfg.JWTSigningKey) < 32 {
		problems = append(problems, "JWT_SIGNING_KEY must be at least 32 bytes")
	}
	if len(problems) > 0 {
		return Config{}, errors.New("config: " + strings.Join(problems, "; "))
	}
	return cfg, nil
}

// LoadEnvFiles loads local dotenv files into the process environment (see
// Load). Tools that only need a few variables, like the seed command, call it
// directly instead of loading the full config.
func LoadEnvFiles() error {
	if path := os.Getenv("ENV_FILE"); path != "" {
		if err := godotenv.Load(path); err != nil {
			return fmt.Errorf("config: load ENV_FILE %s: %w", path, err)
		}
		return nil
	}
	// godotenv.Load never overrides a variable that is already set, so the
	// first file to define a variable wins.
	for _, path := range []string{".env", ".env.development"} {
		err := godotenv.Load(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("config: load %s: %w", path, err)
		}
	}
	return nil
}

func getenv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func duration(key string, fallback time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 15m or 168h", key)
	}
	return d, nil
}

func integer(key string, fallback int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return n, nil
}

func splitList(v string) []string {
	var out []string
	for s := range strings.SplitSeq(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
