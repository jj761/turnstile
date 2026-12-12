// Package config loads, overrides via environment, and validates Turnstile configuration.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds the complete Turnstile runtime configuration.
type Config struct {
	NodeID         string        `yaml:"node_id"`
	Listen         string        `yaml:"listen"`
	AdminListen    string        `yaml:"admin_listen"`
	Upstream       string        `yaml:"upstream"`
	Mode           string        `yaml:"mode"`
	Redis          RedisConfig   `yaml:"redis"`
	BypassPaths    []string      `yaml:"bypass_paths"`
	TrustedProxies []string      `yaml:"trusted_proxies"`
	Cookies        CookiesConfig `yaml:"cookies"`
	Gate           GateConfig    `yaml:"gate"`
	Room           RoomConfig    `yaml:"room"`
	PoW            PoWConfig     `yaml:"pow"`
	RateLimit      RateLimitCfg  `yaml:"ratelimit"`
	Admin          AdminConfig   `yaml:"admin"`

	// Compiled/parsed fields populated during Validate.
	UpstreamURL   *url.URL         `yaml:"-"`
	BypassRegexes []*regexp.Regexp `yaml:"-"`
	TrustedCIDRs  []*net.IPNet     `yaml:"-"`
	OpensAtTime   time.Time        `yaml:"-"`
	Keys          []SigningKey     `yaml:"-"`
	AdminToken    string           `yaml:"-"`
	AllowReset    bool             `yaml:"-"`
}

// SigningKey holds a named HMAC key from TURNSTILE_KEYS.
type SigningKey struct {
	ID     string
	Secret []byte
}

// RedisConfig configures the Redis connection and key prefix.
type RedisConfig struct {
	Addr      string `yaml:"addr"`
	Password  string `yaml:"password"`
	DB        int    `yaml:"db"`
	KeyPrefix string `yaml:"key_prefix"`
}

// CookiesConfig configures cookie naming and attributes.
type CookiesConfig struct {
	Prefix string `yaml:"prefix"`
	Secure bool   `yaml:"secure"`
}

// GateConfig configures the adaptive concurrency limiter and queueing gate.
type GateConfig struct {
	Algorithm    string          `yaml:"algorithm"`
	QueueTimeout time.Duration   `yaml:"queue_timeout"`
	DropRTT      time.Duration   `yaml:"drop_rtt"`
	Fixed        FixedConfig     `yaml:"fixed"`
	AIMD         AIMDConfig      `yaml:"aimd"`
	Gradient2    Gradient2Config `yaml:"gradient2"`
}

// FixedConfig configures the fixed concurrency limiter.
type FixedConfig struct {
	Limit int `yaml:"limit"`
}

// AIMDConfig configures the AIMD concurrency limiter.
type AIMDConfig struct {
	Initial int     `yaml:"initial"`
	Min     int     `yaml:"min"`
	Max     int     `yaml:"max"`
	Backoff float64 `yaml:"backoff"`
}

// Gradient2Config configures the Gradient2 concurrency limiter.
type Gradient2Config struct {
	Initial    int     `yaml:"initial"`
	Min        int     `yaml:"min"`
	Max        int     `yaml:"max"`
	Tolerance  float64 `yaml:"tolerance"`
	Smoothing  float64 `yaml:"smoothing"`
	LongWindow int     `yaml:"long_window"`
}

// RoomConfig configures the waiting room and admission controller.
type RoomConfig struct {
	EventID        string           `yaml:"event_id"`
	OpensAt        string           `yaml:"opens_at"`
	TicketTTL      time.Duration    `yaml:"ticket_ttl"`
	PassTTL        time.Duration    `yaml:"pass_ttl"`
	PassIdle       time.Duration    `yaml:"pass_idle"`
	SLOP95         time.Duration    `yaml:"slo_p95"`
	Rate           RoomRateConfig   `yaml:"rate"`
	Activate       ActivateConfig   `yaml:"activate"`
	Deactivate     DeactivateConfig `yaml:"deactivate"`
	MaxActiveUsers int              `yaml:"max_active_users"`
	Branding       BrandingConfig   `yaml:"branding"`
}

// RoomRateConfig configures admission rate bounds and AIMD steps.
type RoomRateConfig struct {
	Initial        float64 `yaml:"initial"`
	Min            float64 `yaml:"min"`
	Max            float64 `yaml:"max"`
	IncreasePct    float64 `yaml:"increase_pct"`
	IncreaseMin    float64 `yaml:"increase_min"`
	DecreaseFactor float64 `yaml:"decrease_factor"`
}

// ActivateConfig configures auto-mode activation thresholds.
type ActivateConfig struct {
	ShedRatio float64 `yaml:"shed_ratio"`
	Ticks     int     `yaml:"ticks"`
}

// DeactivateConfig configures auto-mode deactivation thresholds.
type DeactivateConfig struct {
	UtilBelow   float64 `yaml:"util_below"`
	CalmSeconds int     `yaml:"calm_seconds"`
}

// BrandingConfig configures waiting room display text.
type BrandingConfig struct {
	Title   string `yaml:"title"`
	Message string `yaml:"message"`
}

// PoWConfig configures adaptive proof-of-work difficulty.
type PoWConfig struct {
	Enabled          bool    `yaml:"enabled"`
	BaseBits         int     `yaml:"base_bits"`
	MaxBits          int     `yaml:"max_bits"`
	BaselineJoinRate float64 `yaml:"baseline_join_rate"`
}

// RateLimitCfg configures per-IP GCRA rate limiting.
type RateLimitCfg struct {
	JoinPerMinute int `yaml:"join_per_minute"`
	JoinBurst     int `yaml:"join_burst"`
}

// AdminConfig configures admin listener authentication and observability links.
type AdminConfig struct {
	TokenEnv      string `yaml:"token_env"`
	PrometheusURL string `yaml:"prometheus_url"`
}

// Default returns a Config populated with §6.9 defaults.
func Default() Config {
	return Config{
		Listen:      ":8080",
		AdminListen: ":9091",
		Upstream:    "http://gradebook:8081",
		Mode:        "auto",
		Redis: RedisConfig{
			Addr:      "redis:6379",
			KeyPrefix: "ts",
		},
		BypassPaths:    []string{`^/static/`, `^/favicon\.ico$`, `^/healthz$`},
		TrustedProxies: []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"},
		Cookies: CookiesConfig{
			Prefix: "ts_",
			Secure: true,
		},
		Gate: GateConfig{
			Algorithm:    "gradient2",
			QueueTimeout: 2 * time.Second,
			DropRTT:      5 * time.Second,
			Fixed:        FixedConfig{Limit: 100},
			AIMD:         AIMDConfig{Initial: 20, Min: 5, Max: 1000, Backoff: 0.9},
			Gradient2:    Gradient2Config{Initial: 20, Min: 5, Max: 1000, Tolerance: 1.5, Smoothing: 0.2, LongWindow: 600},
		},
		Room: RoomConfig{
			EventID:   "results-day",
			TicketTTL: 6 * time.Hour,
			PassTTL:   30 * time.Minute,
			PassIdle:  10 * time.Minute,
			SLOP95:    300 * time.Millisecond,
			Rate: RoomRateConfig{
				Initial:        5,
				Min:            1,
				Max:            2000,
				IncreasePct:    3,
				IncreaseMin:    2,
				DecreaseFactor: 0.85,
			},
			Activate:   ActivateConfig{ShedRatio: 0.01, Ticks: 3},
			Deactivate: DeactivateConfig{UtilBelow: 0.5, CalmSeconds: 60},
			Branding: BrandingConfig{
				Title:   "Results Portal",
				Message: "High demand right now. You are in line and will be let in automatically.",
			},
		},
		PoW: PoWConfig{
			Enabled:          true,
			BaseBits:         16,
			MaxBits:          22,
			BaselineJoinRate: 50,
		},
		RateLimit: RateLimitCfg{
			JoinPerMinute: 60,
			JoinBurst:     20,
		},
		Admin: AdminConfig{
			TokenEnv:      "TURNSTILE_ADMIN_TOKEN",
			PrometheusURL: "http://prometheus:9090",
		},
	}
}

// Load reads YAML from path (if non-empty), applies TURNSTILE_* env overrides, and validates.
func Load(path string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path) //nolint:gosec // explicit config path from CLI/env
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	var errs []error
	applyEnvOverrides(reflect.ValueOf(&cfg).Elem(), "TURNSTILE", getenv, &errs)

	if cfg.NodeID == "" {
		if hn, err := os.Hostname(); err == nil && hn != "" {
			cfg.NodeID = hn
		} else {
			cfg.NodeID = "turnstile-node"
		}
	}

	cfg.Keys = parseKeys(getenv("TURNSTILE_KEYS"), &errs)
	if cfg.Admin.TokenEnv != "" {
		cfg.AdminToken = getenv(cfg.Admin.TokenEnv)
	}
	cfg.AllowReset = getenv("TURNSTILE_ALLOW_RESET") == "1" || strings.EqualFold(getenv("TURNSTILE_ALLOW_RESET"), "true")

	if err := cfg.Validate(); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

func applyEnvOverrides(v reflect.Value, prefix string, getenv func(string) string, errs *[]error) {
	t := v.Type()
	for i := range v.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("yaml")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		envName := prefix + "_" + strings.ToUpper(name)
		fv := v.Field(i)

		if fv.Kind() == reflect.Struct {
			applyEnvOverrides(fv, envName, getenv, errs)
			continue
		}

		raw := getenv(envName)
		if raw == "" {
			continue
		}

		if fv.Type() == reflect.TypeFor[time.Duration]() {
			d, err := time.ParseDuration(raw)
			if err != nil {
				*errs = append(*errs, fmt.Errorf("%s=%q: invalid duration: %w", envName, raw, err))
				continue
			}
			fv.SetInt(int64(d))
			continue
		}

		switch fv.Kind() {
		case reflect.String:
			fv.SetString(raw)
		case reflect.Bool:
			b, err := strconv.ParseBool(raw)
			if err != nil {
				*errs = append(*errs, fmt.Errorf("%s=%q: invalid bool: %w", envName, raw, err))
				continue
			}
			fv.SetBool(b)
		case reflect.Int:
			n, err := strconv.Atoi(raw)
			if err != nil {
				*errs = append(*errs, fmt.Errorf("%s=%q: invalid int: %w", envName, raw, err))
				continue
			}
			fv.SetInt(int64(n))
		case reflect.Float64:
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				*errs = append(*errs, fmt.Errorf("%s=%q: invalid float: %w", envName, raw, err))
				continue
			}
			fv.SetFloat(f)
		case reflect.Slice:
			if fv.Type().Elem().Kind() == reflect.String {
				parts := strings.Split(raw, ",")
				out := make([]string, 0, len(parts))
				for _, p := range parts {
					p = strings.TrimSpace(p)
					if p != "" {
						out = append(out, p)
					}
				}
				fv.Set(reflect.ValueOf(out))
			}
		}
	}
}

func parseKeys(raw string, errs *[]error) []SigningKey {
	if strings.TrimSpace(raw) == "" {
		*errs = append(*errs, fmt.Errorf("TURNSTILE_KEYS is required"))
		return nil
	}
	parts := strings.Split(raw, ",")
	keys := make([]SigningKey, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kid, b64, ok := strings.Cut(part, ":")
		if !ok || kid == "" || b64 == "" {
			*errs = append(*errs, fmt.Errorf("TURNSTILE_KEYS entry %q must be kid:base64", kid))
			continue
		}
		sec, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			sec, err = base64.RawStdEncoding.DecodeString(b64)
			if err != nil {
				*errs = append(*errs, fmt.Errorf("TURNSTILE_KEYS[%s]: invalid base64: %w", kid, err))
				continue
			}
		}
		if len(sec) < 32 {
			*errs = append(*errs, fmt.Errorf("TURNSTILE_KEYS[%s]: key length %d < 32 bytes", kid, len(sec)))
			continue
		}
		keys = append(keys, SigningKey{ID: kid, Secret: sec})
	}
	if len(keys) == 0 {
		*errs = append(*errs, fmt.Errorf("TURNSTILE_KEYS must contain at least one valid key"))
	}
	return keys
}

// Validate checks every configuration field and collects all errors at once.
func (c *Config) Validate() error {
	var errs []error

	if c.Listen == "" {
		errs = append(errs, fmt.Errorf("listen must not be empty"))
	}
	if c.AdminListen == "" {
		errs = append(errs, fmt.Errorf("admin_listen must not be empty"))
	}
	u, err := url.Parse(c.Upstream)
	if err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, fmt.Errorf("upstream %q must be a valid URL with scheme and host", c.Upstream))
	} else {
		c.UpstreamURL = u
	}

	switch c.Mode {
	case "off", "limiter", "auto", "always":
	default:
		errs = append(errs, fmt.Errorf("mode %q must be one of off|limiter|auto|always", c.Mode))
	}

	if c.Redis.Addr == "" {
		errs = append(errs, fmt.Errorf("redis.addr must not be empty"))
	}
	if c.Redis.KeyPrefix == "" {
		errs = append(errs, fmt.Errorf("redis.key_prefix must not be empty"))
	}
	if c.Cookies.Prefix == "" {
		errs = append(errs, fmt.Errorf("cookies.prefix must not be empty"))
	}

	c.BypassRegexes = make([]*regexp.Regexp, 0, len(c.BypassPaths))
	for _, pat := range c.BypassPaths {
		re, err := regexp.Compile(pat)
		if err != nil {
			errs = append(errs, fmt.Errorf("bypass_paths %q: invalid regex: %w", pat, err))
			continue
		}
		c.BypassRegexes = append(c.BypassRegexes, re)
	}

	c.TrustedCIDRs = make([]*net.IPNet, 0, len(c.TrustedProxies))
	for _, cidr := range c.TrustedProxies {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			errs = append(errs, fmt.Errorf("trusted_proxies %q: invalid CIDR: %w", cidr, err))
			continue
		}
		c.TrustedCIDRs = append(c.TrustedCIDRs, ipNet)
	}

	switch c.Gate.Algorithm {
	case "fixed", "aimd", "gradient2":
	default:
		errs = append(errs, fmt.Errorf("gate.algorithm %q must be fixed|aimd|gradient2", c.Gate.Algorithm))
	}
	if c.Gate.QueueTimeout <= 0 {
		errs = append(errs, fmt.Errorf("gate.queue_timeout must be > 0"))
	}
	if c.Gate.DropRTT <= 0 {
		errs = append(errs, fmt.Errorf("gate.drop_rtt must be > 0"))
	}
	if c.Gate.Fixed.Limit < 1 {
		errs = append(errs, fmt.Errorf("gate.fixed.limit must be >= 1"))
	}
	if c.Gate.AIMD.Min < 1 || c.Gate.AIMD.Min > c.Gate.AIMD.Initial || c.Gate.AIMD.Initial > c.Gate.AIMD.Max {
		errs = append(errs, fmt.Errorf("gate.aimd bounds invalid: need 1 <= min(%d) <= initial(%d) <= max(%d)",
			c.Gate.AIMD.Min, c.Gate.AIMD.Initial, c.Gate.AIMD.Max))
	}
	if c.Gate.AIMD.Backoff <= 0 || c.Gate.AIMD.Backoff >= 1 {
		errs = append(errs, fmt.Errorf("gate.aimd.backoff %v must be in (0, 1)", c.Gate.AIMD.Backoff))
	}
	if c.Gate.Gradient2.Min < 1 || c.Gate.Gradient2.Min > c.Gate.Gradient2.Initial || c.Gate.Gradient2.Initial > c.Gate.Gradient2.Max {
		errs = append(errs, fmt.Errorf("gate.gradient2 bounds invalid: need 1 <= min(%d) <= initial(%d) <= max(%d)",
			c.Gate.Gradient2.Min, c.Gate.Gradient2.Initial, c.Gate.Gradient2.Max))
	}
	if c.Gate.Gradient2.Tolerance < 1.0 {
		errs = append(errs, fmt.Errorf("gate.gradient2.tolerance must be >= 1.0"))
	}
	if c.Gate.Gradient2.Smoothing <= 0 || c.Gate.Gradient2.Smoothing > 1 {
		errs = append(errs, fmt.Errorf("gate.gradient2.smoothing must be in (0, 1]"))
	}
	if c.Gate.Gradient2.LongWindow < 1 {
		errs = append(errs, fmt.Errorf("gate.gradient2.long_window must be >= 1"))
	}

	if c.Room.EventID == "" {
		errs = append(errs, fmt.Errorf("room.event_id must not be empty"))
	}
	if c.Room.OpensAt != "" {
		ts, err := time.Parse(time.RFC3339, c.Room.OpensAt)
		if err != nil {
			errs = append(errs, fmt.Errorf("room.opens_at %q: invalid RFC3339: %w", c.Room.OpensAt, err))
		} else {
			c.OpensAtTime = ts
		}
	}
	if c.Room.TicketTTL <= 0 || c.Room.PassTTL <= 0 || c.Room.PassIdle <= 0 || c.Room.SLOP95 <= 0 {
		errs = append(errs, fmt.Errorf("room TTLs and slo_p95 must be > 0"))
	}
	if c.Room.Rate.Min <= 0 || c.Room.Rate.Min > c.Room.Rate.Initial || c.Room.Rate.Initial > c.Room.Rate.Max {
		errs = append(errs, fmt.Errorf("room.rate bounds invalid: need 0 < min(%v) <= initial(%v) <= max(%v)",
			c.Room.Rate.Min, c.Room.Rate.Initial, c.Room.Rate.Max))
	}
	if c.Room.Rate.DecreaseFactor <= 0 || c.Room.Rate.DecreaseFactor >= 1 {
		errs = append(errs, fmt.Errorf("room.rate.decrease_factor must be in (0, 1)"))
	}
	if c.Room.Activate.ShedRatio < 0 || c.Room.Activate.Ticks < 1 {
		errs = append(errs, fmt.Errorf("room.activate invalid"))
	}
	if c.Room.Deactivate.UtilBelow <= 0 || c.Room.Deactivate.CalmSeconds < 1 {
		errs = append(errs, fmt.Errorf("room.deactivate invalid"))
	}
	if c.PoW.Enabled {
		if c.PoW.BaseBits < 0 || c.PoW.BaseBits > c.PoW.MaxBits || c.PoW.MaxBits > 32 || c.PoW.BaselineJoinRate <= 0 {
			errs = append(errs, fmt.Errorf("pow bounds invalid"))
		}
	}
	if c.RateLimit.JoinPerMinute < 1 || c.RateLimit.JoinBurst < 1 {
		errs = append(errs, fmt.Errorf("ratelimit values must be >= 1"))
	}
	if c.Admin.PrometheusURL != "" {
		if pu, err := url.Parse(c.Admin.PrometheusURL); err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			errs = append(errs, fmt.Errorf("admin.prometheus_url %q must be an http(s) URL with host", c.Admin.PrometheusURL))
		}
	}

	return errors.Join(errs...)
}
