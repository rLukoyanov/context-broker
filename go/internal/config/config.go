package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

const devAdminToken = "cb_adm_dev_token_change_me"

type Pricing struct {
	InputPerMillionUSD      float64
	OutputPerMillionUSD     float64
	CacheReadPerMillionUSD  float64
	CacheWritePerMillionUSD float64
}

type Config struct {
	Env                  string
	Host                 string
	Port                 int
	MCPHost              string // standalone cmd/cb-mcp HTTP listener host
	MCPPort              int    // standalone cmd/cb-mcp HTTP listener port
	AdaptersFile         string // optional path to adapters.json with HTTP pull adapters
	AdaptersJSON         string // optional inline adapters JSON (wins over file)
	DatabaseURL          string
	WorkspaceID          string
	AdminToken           string
	IngestToken          string // optional V1 telemetry-ingest token (hooks/gateway manifests & events)
	AllowedHosts         []string
	AllowedOrigins       []string
	LeaseSweepInterval   int // milliseconds between expiry sweeps
	AutoMigrate          bool
	ExpectedTurns        int
	ExpectedOutputTokens int
	RefreshTokenCap      int
	Pricing              Pricing
	Experiment           ExperimentConfig
	LearnedPSuccess      LearnedPSuccessConfig
}

func Load() (Config, error) {
	cfg := Config{
		Env:                  getEnv("NODE_ENV", "development"),
		Host:                 getEnv("HOST", "127.0.0.1"),
		Port:                 getIntEnv("PORT", 8787),
		MCPHost:              getEnv("MCP_HOST", getEnv("HOST", "127.0.0.1")),
		MCPPort:              getIntEnv("MCP_PORT", 8788),
		AdaptersFile:         os.Getenv("CB_ADAPTERS_FILE"),
		AdaptersJSON:         os.Getenv("CB_ADAPTERS_JSON"),
		DatabaseURL:          getEnv("DATABASE_URL", "postgres://context_broker:context_broker@localhost:54329/context_broker"),
		WorkspaceID:          getEnv("CB_WORKSPACE_ID", "ws_default"),
		AdminToken:           os.Getenv("CB_ADMIN_TOKEN"),
		IngestToken:          os.Getenv("CB_INGEST_TOKEN"),
		AllowedHosts:         getListEnv("CB_ALLOWED_HOSTS"),
		AllowedOrigins:       getListEnv("CB_ALLOWED_ORIGINS"),
		LeaseSweepInterval:   getIntEnv("LEASE_SWEEP_INTERVAL_MS", 5000),
		AutoMigrate:          getBoolEnv("CB_AUTO_MIGRATE", true),
		ExpectedTurns:        getIntEnv("CB_EXPECTED_TURNS", 6),
		ExpectedOutputTokens: getIntEnv("CB_EXPECTED_OUTPUT_TOKENS", 2500),
		RefreshTokenCap:      getIntEnv("CB_REFRESH_TOKEN_CAP", 400),
		Pricing: Pricing{
			InputPerMillionUSD:      getFloatEnv("CB_PRICE_INPUT_PER_MTOK", 3.0),
			OutputPerMillionUSD:     getFloatEnv("CB_PRICE_OUTPUT_PER_MTOK", 15.0),
			CacheReadPerMillionUSD:  getFloatEnv("CB_PRICE_CACHE_READ_PER_MTOK", 0.3),
			CacheWritePerMillionUSD: getFloatEnv("CB_PRICE_CACHE_WRITE_PER_MTOK", 3.75),
		},
	}
	learned, err := ParseLearnedPSuccess(getEnv("CB_LEARNED_PSUCCESS", LearnedPSuccessOff), getFloatEnv("CB_LEARNED_PSUCCESS_PRIOR", 8.0), getIntEnv("CB_LEARNED_PSUCCESS_MIN_SAMPLES", 10))
	if err != nil {
		return cfg, err
	}
	cfg.LearnedPSuccess = learned
	if cfg.Env == "production" {
		if cfg.AdminToken == "" {
			return cfg, fmt.Errorf("CB_ADMIN_TOKEN is required when NODE_ENV=production")
		}
		if cfg.AdminToken == devAdminToken {
			return cfg, fmt.Errorf("CB_ADMIN_TOKEN must be changed from the development default in production")
		}
	}
	if cfg.IngestToken != "" && cfg.IngestToken == cfg.AdminToken {
		return cfg, fmt.Errorf("CB_INGEST_TOKEN must be different from CB_ADMIN_TOKEN")
	}
	exp, err := ParseExperiment(os.Getenv("CB_EXPERIMENT_CONFIG"))
	if err != nil {
		return cfg, err
	}
	cfg.Experiment = exp
	if cfg.AdminToken == "" {
		cfg.AdminToken = devAdminToken
	}
	if cfg.LeaseSweepInterval <= 0 {
		cfg.LeaseSweepInterval = 5000
	}
	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getIntEnv(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		panic(fmt.Sprintf("invalid integer env %s=%q", key, v))
	}
	return n
}

func getFloatEnv(key string, fallback float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		panic(fmt.Sprintf("invalid number env %s=%q", key, v))
	}
	return n
}

func getBoolEnv(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func getListEnv(key string) []string {
	raw := os.Getenv(key)
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
