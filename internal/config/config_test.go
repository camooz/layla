package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadDefaultsAndInheritance(t *testing.T) {
	path := writeConfig(t, `
server:
  grpc_addr: ":18080"
limits:
  default:
    rate_per_second: 5
    burst: 10
    key_ttl: 30s
  routes:
    "GET /x":
      rate_per_second: 7
  tenants:
    acme:
      fail_open: true
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Server.GRPCAddr != ":18080" {
		t.Fatalf("grpc_addr = %q, want :18080", cfg.Server.GRPCAddr)
	}
	if cfg.Server.MetricsAddr != ":9090" {
		t.Fatalf("metrics_addr = %q, want default :9090", cfg.Server.MetricsAddr)
	}
	if cfg.Redis.Addr != "localhost:6379" {
		t.Fatalf("redis.addr = %q, want default localhost:6379", cfg.Redis.Addr)
	}

	resolver := cfg.Limits.ToResolver()
	route := resolver.Resolve("GET /x", "")
	if route.RatePerSecond != 7 || route.Burst != 10 || route.KeyTTL != 30*time.Second || route.FailOpen {
		t.Fatalf("route policy = %+v, want inherited burst/ttl and route rate", route)
	}

	tenant := resolver.Resolve("", "acme")
	if tenant.RatePerSecond != 5 || tenant.Burst != 10 || !tenant.FailOpen {
		t.Fatalf("tenant policy = %+v, want inherited rate/burst and fail_open=true", tenant)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("Load() error = nil, want error for missing file")
	}
}

func TestLoadUnknownField(t *testing.T) {
	path := writeConfig(t, `
server:
  grpc_addr: ":50051"
  unknown: true
`)
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error for unknown field")
	}
}

func TestLoadInvalidDuration(t *testing.T) {
	path := writeConfig(t, `
server:
  shutdown_timeout: not-a-duration
`)
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error for invalid duration")
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("RATEL_GRPC_ADDR", ":19999")
	t.Setenv("RATEL_REDIS_ADDR", "redis:6379")
	t.Setenv("RATEL_REDIS_DB", "3")
	t.Setenv("RATEL_METRICS_ENABLED", "false")
	t.Setenv("RATEL_LOG_LEVEL", "debug")

	path := writeConfig(t, "server: {}\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.GRPCAddr != ":19999" || cfg.Redis.Addr != "redis:6379" || cfg.Redis.DB != 3 {
		t.Fatalf("env overrides not applied: %+v", cfg)
	}
	if cfg.Telemetry.MetricsEnabled {
		t.Fatal("metrics_enabled = true, want false from env")
	}
	if cfg.Log.Level != "debug" {
		t.Fatalf("log.level = %q, want debug", cfg.Log.Level)
	}
}

func TestEnvInvalidDB(t *testing.T) {
	t.Setenv("RATEL_REDIS_DB", "not-an-int")
	path := writeConfig(t, "server: {}\n")
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error for invalid RATEL_REDIS_DB")
	}
}

func TestValidateRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{
			name: "empty grpc addr",
			mutate: func(cfg *Config) {
				cfg.Server.GRPCAddr = ""
			},
			want: "server.grpc_addr",
		},
		{
			name: "bad log level",
			mutate: func(cfg *Config) {
				cfg.Log.Level = "verbose"
			},
			want: "log.level",
		},
		{
			name: "non-positive rate",
			mutate: func(cfg *Config) {
				cfg.Limits.Default.RatePerSecond = 0
			},
			want: "rate_per_second",
		},
		{
			name: "short key ttl",
			mutate: func(cfg *Config) {
				cfg.Limits.Default.KeyTTL = Duration(500 * time.Millisecond)
			},
			want: "key_ttl",
		},
		{
			name: "empty route name",
			mutate: func(cfg *Config) {
				cfg.Limits.Routes = map[string]Policy{"": {}}
			},
			want: "empty route name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			tt.mutate(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() error = %q, want substring %q", err, tt.want)
			}
		})
	}
}

func TestRepositoryConfigLoads(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "config.yaml"))
	if err != nil {
		t.Fatalf("Load repository config.yaml: %v", err)
	}
	if cfg.Limits.ToResolver().Resolve("", "").RatePerSecond <= 0 {
		t.Fatal("default policy was not populated")
	}
}
