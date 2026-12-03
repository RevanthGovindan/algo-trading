package config

import (
	"os"
	"path/filepath"
	"testing"
)

func testRoot(t *testing.T, dotenv string) string {
	t.Helper()
	root := t.TempDir()
	raw, err := os.ReadFile("../../config/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "config.yaml"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if dotenv != "" {
		if err := os.WriteFile(filepath.Join(root, ".env"), []byte(dotenv), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestLoadFromEnvironmentWithoutDotEnv(t *testing.T) {
	t.Setenv("KITE_API_KEY", "k")
	t.Setenv("KITE_API_SECRET", "s")
	t.Setenv("POSTGRES_PASSWORD", "pw")
	t.Setenv("ALGO_DB_HOST", "postgres")
	t.Setenv("ALGO_DB_PORT", "5432")
	cfg, err := Load(testRoot(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Secrets.KiteAPIKey != "k" || cfg.Database.Host != "postgres" || cfg.Database.Port != 5432 {
		t.Fatalf("got %+v %+v", cfg.Secrets.KiteAPIKey, cfg.Database)
	}
}

func TestEnvironmentOverridesDotEnv(t *testing.T) {
	t.Setenv("KITE_API_KEY", "from-env")
	cfg, err := Load(testRoot(t, "KITE_API_KEY=from-file\nKITE_API_SECRET=s\nPOSTGRES_PASSWORD=pw\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Secrets.KiteAPIKey != "from-env" || cfg.Secrets.KiteAPISecret != "s" {
		t.Fatalf("got key=%q secret=%q", cfg.Secrets.KiteAPIKey, cfg.Secrets.KiteAPISecret)
	}
}

func TestMissingSecretsFail(t *testing.T) {
	for _, k := range []string{"KITE_API_KEY", "KITE_API_SECRET", "POSTGRES_PASSWORD"} {
		t.Setenv(k, "")
	}
	if _, err := Load(testRoot(t, "")); err == nil {
		t.Fatal("expected error without secrets")
	}
}
