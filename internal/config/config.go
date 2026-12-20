// Package config loads and validates the ratel YAML configuration.
package config

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/gustavo/ratel/internal/limiter"
)

// Duration is a time.Duration that unmarshals from Go duration strings such as "500ms".
type Duration time.Duration

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var raw string
	if err := value.Decode(&raw); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML implements yaml.Marshaler.
func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

// Std returns the duration as a time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

// Config is the root configuration document.
type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Redis     RedisConfig     `yaml:"redis"`
	Telemetry TelemetryConfig `yaml:"telemetry"`
	Log       LogConfig       `yaml:"log"`
	Limits    LimitsConfig    `yaml:"limits"`
}

// ServerConfig controls the gRPC listener and graceful shutdown.
type ServerConfig struct {
	GRPCAddr        string   `yaml:"grpc_addr"`
	MetricsAddr     string   `yaml:"metrics_addr"`
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
	MaxRecvMsgSize  int      `yaml:"max_recv_msg_size"`
}

// RedisConfig controls the Redis client and key namespace.
type RedisConfig struct {
	Addr         string   `yaml:"addr"`
	Password     string   `yaml:"password"`
	DB           int      `yaml:"db"`
	DialTimeout  Duration `yaml:"dial_timeout"`
	ReadTimeout  Duration `yaml:"read_timeout"`
	WriteTimeout Duration `yaml:"write_timeout"`
	PoolSize     int      `yaml:"pool_size"`
	KeyPrefix    string   `yaml:"key_prefix"`
}

// TelemetryConfig controls OTLP tracing and the Prometheus metrics registry.
type TelemetryConfig struct {
	ServiceName    string `yaml:"service_name"`
	OTLPEndpoint   string `yaml:"otlp_endpoint"`
	OTLPInsecure   bool   `yaml:"otlp_insecure"`
	MetricsEnabled bool   `yaml:"metrics_enabled"`
}

// LogConfig controls the slog handler.
type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// LimitsConfig holds the default, per-route, and per-tenant token-bucket policies.
//
// Route and tenant policies inherit any zero-valued field from the default
// policy. Route policies win over tenant policies when both match.
type LimitsConfig struct {
	Default Policy            `yaml:"default"`
	Routes  map[string]Policy `yaml:"routes"`
	Tenants map[string]Policy `yaml:"tenants"`
}

// Policy is a configurable token-bucket policy. A nil FailOpen inherits the
// default policy's value; zero numeric fields also inherit from the default.
type Policy struct {
	RatePerSecond float64  `yaml:"rate_per_second"`
	Burst         int64    `yaml:"burst"`
	FailOpen      *bool    `yaml:"fail_open"`
	KeyTTL        Duration `yaml:"key_ttl"`
}

// ToLimiter converts a config policy to the limiter domain type.
func (p Policy) ToLimiter() limiter.Policy {
	failOpen := false
	if p.FailOpen != nil {
		failOpen = *p.FailOpen
	}
	return limiter.Policy{
		RatePerSecond: p.RatePerSecond,
		Burst:         p.Burst,
		FailOpen:      failOpen,
		KeyTTL:        p.KeyTTL.Std(),
	}
}

func (p Policy) mergedWith(fallback Policy) Policy {
	out := p
	if out.RatePerSecond == 0 {
		out.RatePerSecond = fallback.RatePerSecond
	}
	if out.Burst == 0 {
		out.Burst = fallback.Burst
	}
	if out.KeyTTL == 0 {
		out.KeyTTL = fallback.KeyTTL
	}
	if out.FailOpen == nil {
		out.FailOpen = fallback.FailOpen
	}
	return out
}

func (p Policy) validate(path string) error {
	if math.IsNaN(p.RatePerSecond) || math.IsInf(p.RatePerSecond, 0) || p.RatePerSecond <= 0 {
		return fmt.Errorf("%s.rate_per_second must be a finite positive number", path)
	}
	if p.Burst <= 0 {
		return fmt.Errorf("%s.burst must be positive", path)
	}
	if p.KeyTTL.Std() < time.Second {
		return fmt.Errorf("%s.key_ttl must be at least 1s", path)
	}
	return nil
}

// ToResolver builds the limiter policy resolver, applying inheritance.
func (c LimitsConfig) ToResolver() *limiter.Resolver {
	routes := make(map[string]limiter.Policy, len(c.Routes))
	for name, policy := range c.Routes {
		routes[name] = policy.mergedWith(c.Default).ToLimiter()
	}
	tenants := make(map[string]limiter.Policy, len(c.Tenants))
	for name, policy := range c.Tenants {
		tenants[name] = policy.mergedWith(c.Default).ToLimiter()
	}
	return limiter.NewResolver(c.Default.ToLimiter(), routes, tenants)
}

// Default returns the configuration used for local development.
func Default() Config {
	return Config{
		Server: ServerConfig{
			GRPCAddr:        ":50051",
			MetricsAddr:     ":9090",
			ShutdownTimeout: Duration(10 * time.Second),
			MaxRecvMsgSize:  4 << 20,
		},
		Redis: RedisConfig{
			Addr:         "localhost:6379",
			DialTimeout:  Duration(2 * time.Second),
			ReadTimeout:  Duration(500 * time.Millisecond),
			WriteTimeout: Duration(500 * time.Millisecond),
			PoolSize:     20,
			KeyPrefix:    "ratel:",
		},
		Telemetry: TelemetryConfig{
			ServiceName:    "ratel",
			OTLPInsecure:   true,
			MetricsEnabled: true,
		},
		Log: LogConfig{
			Level:  "info",
			Format: "json",
		},
		Limits: LimitsConfig{
			Default: Policy{
				RatePerSecond: 10,
				Burst:         20,
				FailOpen:      boolPtr(false),
				KeyTTL:        Duration(10 * time.Minute),
			},
		},
	}
}

func boolPtr(v bool) *bool {
	return &v
}

// Load reads a YAML file over the defaults, applies environment overrides, and validates.
//
// A path of "-" reads from stdin.
func Load(path string) (Config, error) {
	cfg := Default()

	if path != "" {
		var (
			reader io.Reader
			file   *os.File
		)
		if path == "-" {
			reader = os.Stdin
		} else {
			opened, err := os.Open(path)
			if err != nil {
				return Config{}, fmt.Errorf("open config %q: %w", path, err)
			}
			file = opened
			defer func() {
				_ = file.Close()
			}()
			reader = file
		}

		decoder := yaml.NewDecoder(reader)
		decoder.KnownFields(true)
		if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return Config{}, fmt.Errorf("decode config %q: %w", path, err)
		}
	}

	if err := applyEnv(&cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) error {
	overrides := []struct {
		name   string
		target *string
	}{
		{"RATEL_GRPC_ADDR", &cfg.Server.GRPCAddr},
		{"RATEL_METRICS_ADDR", &cfg.Server.MetricsAddr},
		{"RATEL_REDIS_ADDR", &cfg.Redis.Addr},
		{"RATEL_REDIS_PASSWORD", &cfg.Redis.Password},
		{"RATEL_OTLP_ENDPOINT", &cfg.Telemetry.OTLPEndpoint},
		{"RATEL_LOG_LEVEL", &cfg.Log.Level},
		{"RATEL_LOG_FORMAT", &cfg.Log.Format},
	}
	for _, override := range overrides {
		if value, ok := os.LookupEnv(override.name); ok {
			*override.target = value
		}
	}

	if value, ok := os.LookupEnv("RATEL_REDIS_DB"); ok {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("RATEL_REDIS_DB: %w", err)
		}
		cfg.Redis.DB = parsed
	}
	if value, ok := os.LookupEnv("RATEL_METRICS_ENABLED"); ok {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("RATEL_METRICS_ENABLED: %w", err)
		}
		cfg.Telemetry.MetricsEnabled = parsed
	}
	return nil
}

// Validate checks the configuration for values that would fail at runtime.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Server.GRPCAddr) == "" {
		return errors.New("server.grpc_addr must not be empty")
	}
	if strings.TrimSpace(c.Server.MetricsAddr) == "" {
		return errors.New("server.metrics_addr must not be empty")
	}
	if c.Server.ShutdownTimeout.Std() <= 0 {
		return errors.New("server.shutdown_timeout must be positive")
	}
	if c.Server.MaxRecvMsgSize <= 0 {
		return errors.New("server.max_recv_msg_size must be positive")
	}
	if strings.TrimSpace(c.Redis.Addr) == "" {
		return errors.New("redis.addr must not be empty")
	}
	if c.Redis.DialTimeout.Std() <= 0 || c.Redis.ReadTimeout.Std() <= 0 || c.Redis.WriteTimeout.Std() <= 0 {
		return errors.New("redis timeouts must be positive")
	}
	if c.Redis.PoolSize <= 0 {
		return errors.New("redis.pool_size must be positive")
	}
	if c.Redis.KeyPrefix == "" {
		return errors.New("redis.key_prefix must not be empty")
	}
	if strings.TrimSpace(c.Telemetry.ServiceName) == "" {
		return errors.New("telemetry.service_name must not be empty")
	}

	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level %q must be one of debug, info, warn, error", c.Log.Level)
	}
	switch strings.ToLower(c.Log.Format) {
	case "json", "text":
	default:
		return fmt.Errorf("log.format %q must be json or text", c.Log.Format)
	}

	if err := c.Limits.Default.validate("limits.default"); err != nil {
		return err
	}
	for name, policy := range c.Limits.Routes {
		if strings.TrimSpace(name) == "" {
			return errors.New("limits.routes contains an empty route name")
		}
		if err := policy.mergedWith(c.Limits.Default).validate("limits.routes[" + name + "]"); err != nil {
			return err
		}
	}
	for name, policy := range c.Limits.Tenants {
		if strings.TrimSpace(name) == "" {
			return errors.New("limits.tenants contains an empty tenant name")
		}
		if err := policy.mergedWith(c.Limits.Default).validate("limits.tenants[" + name + "]"); err != nil {
			return err
		}
	}
	return nil
}
