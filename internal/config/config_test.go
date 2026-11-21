package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validEnv = `DATABASE_URL=postgres://u:p@localhost:5432/db?sslmode=disable
JWT_SIGNING_KEY=0123456789abcdef0123456789abcdef
S3_BUCKET=from-file
BANK_NAME=Secure Statement Bank
`

// clearEnv unsets the variables these tests touch; t.Setenv restores them afterwards.
func clearEnv(t *testing.T) {
	for _, k := range []string{"ENV_FILE", "DATABASE_URL", "JWT_SIGNING_KEY", "S3_BUCKET", "BANK_NAME"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func TestLoadReadsDotEnvFromWorkingDirectory(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(".env", []byte(validEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.S3Bucket != "from-file" || cfg.BankName != "Secure Statement Bank" {
		t.Fatalf("values not loaded from .env: %+v", cfg)
	}
}

func TestRealEnvironmentWinsOverFile(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(".env", []byte(validEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("S3_BUCKET", "from-environment")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.S3Bucket != "from-environment" {
		t.Fatalf("S3_BUCKET = %q, want the real environment to win", cfg.S3Bucket)
	}
}

func TestEnvFileVariable(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, "custom.env")
	if err := os.WriteFile(path, []byte(validEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENV_FILE", path)
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ENV_FILE", filepath.Join(dir, "missing.env"))
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "missing.env") {
		t.Fatalf("an explicit ENV_FILE that does not exist must fail, got %v", err)
	}
}

func TestDotEnvDevelopmentIsLoaded(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(".env.development", []byte(validEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".env", []byte("S3_BUCKET=from-dot-env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.S3Bucket != "from-dot-env" || cfg.DatabaseURL == "" {
		t.Fatalf(".env should win, .env.development should fill the rest: %+v", cfg)
	}
}

func TestNoFileUsesEnvironmentOnly(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Fatalf("expected missing-variable errors without a file, got %v", err)
	}
}
