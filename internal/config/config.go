// Package config loads the bridge configuration from JSONC files or env vars.
package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type FeishuConfig struct {
	AppID             string `json:"appId"`
	AppSecret         string `json:"appSecret"`
	VerificationToken string `json:"verificationToken"`
	WebhookPort       int    `json:"webhookPort"`
	EncryptKey        string `json:"encryptKey"`
	Domain            types.FeishuDomain
}

type ProgressConfig struct {
	DebounceMs    int `json:"debounceMs"`
	MaxDebounceMs int `json:"maxDebounceMs"`
}

type OpencodeServerConfig struct {
	Command       string   `json:"command"`
	Args          []string `json:"args"`
	IdleTimeoutMs int      `json:"idleTimeoutMs"`
}

type OpencodeConfig struct {
	URL      string                `json:"url"`
	Username string                `json:"username"`
	Password string                `json:"password"`
	CWD      string                `json:"cwd"`
	Server   *OpencodeServerConfig `json:"server"`
}

type CronJob struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Prompt   string `json:"prompt"`
	ChatID   string `json:"chatId"`
}

type CronConfig struct {
	Jobs []CronJob `json:"jobs"`
}

type HeartbeatConfig struct {
	IntervalMs   int64  `json:"intervalMs"`
	StatusChatID string `json:"statusChatId"`
}

// Config is the validated application configuration.
type Config struct {
	Feishu            FeishuConfig     `json:"feishu"`
	DefaultAgent      string           `json:"defaultAgent"`
	DataDir           string           `json:"dataDir"`
	Progress          *ProgressConfig  `json:"progress"`
	Cron              *CronConfig      `json:"cron"`
	Heartbeat         *HeartbeatConfig `json:"heartbeat"`
	MessageDebounceMs int              `json:"messageDebounceMs"`
	Opencode          *OpencodeConfig  `json:"opencode"`
	LarkSignature     bool             `json:"larkSignature"`
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func envInt(name string, fallback int) int {
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// serverPortFromURL returns the explicit port of the opencode server URL. It
// returns "" when the URL has no port (the caller then falls back to 4096).
func serverPortFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return ""
}

// Validate checks the loaded configuration for values that would otherwise
// fail much later (or silently misbehave) at runtime.
func (c *Config) Validate() error {
	if c == nil {
		return fmt.Errorf("config is nil")
	}
	if strings.TrimSpace(c.Feishu.AppID) == "" {
		return fmt.Errorf("feishu.appId is required (set FEISHU_APP_ID or run init)")
	}
	if strings.TrimSpace(c.Feishu.AppSecret) == "" {
		return fmt.Errorf("feishu.appSecret is required (set FEISHU_APP_SECRET or run init)")
	}
	if c.Feishu.WebhookPort <= 0 || c.Feishu.WebhookPort > 65535 {
		return fmt.Errorf("feishu.webhookPort out of range (1-65535): %d", c.Feishu.WebhookPort)
	}
	if c.MessageDebounceMs < 0 {
		return fmt.Errorf("messageDebounceMs must be >= 0, got %d", c.MessageDebounceMs)
	}
	if c.Opencode == nil {
		return fmt.Errorf("opencode config is required")
	}
	if strings.TrimSpace(c.Opencode.URL) == "" {
		return fmt.Errorf("opencode.url is required")
	}
	if c.Opencode.Server == nil {
		return fmt.Errorf("opencode.server is required")
	}
	return nil
}

// ConfigDir mirrors the JS env-loader: ~/.config/opencode-lark.
func ConfigDir() string {
	if v := os.Getenv("OPENCODE_LARK_CONFIG_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".config/opencode-lark"
	}
	return filepath.Join(home, ".config", "opencode-lark")
}

// SearchPaths is the file lookup order.
func SearchPaths() []string {
	return []string{
		"opencode-lark.jsonc",
		"opencode-lark.json",
		"opencode-feishu.jsonc",
		"opencode-feishu.json",
	}
}

// interpolateEnv replaces ${VAR} with the environment value.
func interpolateEnv(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if i+2 < len(s) && s[i] == '$' && s[i+1] == '{' {
			j := strings.IndexByte(s[i+2:], '}')
			if j > 0 {
				name := s[i+2 : i+2+j]
				b.WriteString(os.Getenv(name))
				i += 3 + j
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// stripJSONC removes // and /* */ comments while respecting string literals.
func stripJSONC(s string) string {
	var b strings.Builder
	inString, escape := false, false
	for i := 0; i < len(s); {
		c := s[i]
		if inString {
			b.WriteByte(c)
			if escape {
				escape = false
			} else if c == '\\' {
				escape = true
			} else if c == '"' {
				inString = false
			}
			i++
			continue
		}
		if c == '"' {
			inString = true
			b.WriteByte(c)
			i++
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '/' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '*' {
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func defaultConfig() Config {
	webhookPort := envInt("OPENCODE_FEISHU_PORT", 3000)
	if p := envInt("FEISHU_WEBHOOK_PORT", 0); p > 0 {
		webhookPort = p
	}
	domain := types.DomainFeishu
	if d := strings.ToLower(strings.TrimSpace(env("FEISHU_DOMAIN", ""))); d == "lark" || d == "international" {
		domain = types.DomainLark
	}
	return Config{
		Feishu: FeishuConfig{
			AppID:             env("FEISHU_APP_ID", ""),
			AppSecret:         env("FEISHU_APP_SECRET", ""),
			VerificationToken: env("FEISHU_VERIFICATION_TOKEN", ""),
			WebhookPort:       webhookPort,
			EncryptKey:        env("FEISHU_ENCRYPT_KEY", ""),
			Domain:            domain,
		},
		DefaultAgent: "build",
		DataDir:      "./data",
		// Off by default, matching the TypeScript bridge (debounce is opt-in).
		// A non-zero value still merges rapid messages, but never delays the
		// common case of a single message after a turn ends.
		MessageDebounceMs: 0,
		Opencode: &OpencodeConfig{
			URL:      env("OPENCODE_SERVER_URL", "http://127.0.0.1:4096"),
			Username: env("OPENCODE_SERVER_USERNAME", "opencode"),
			Password: env("OPENCODE_SERVER_PASSWORD", ""),
			CWD:      env("OPENCODE_CWD", ""),
		},
	}
}

// Load reads the first available config file and applies defaults.
func Load(path string) (*Config, error) {
	cfg := defaultConfig()

	var raw []byte
	paths := SearchPaths()
	if path != "" {
		paths = []string{path}
	}
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			raw = data
			break
		}
	}
	if len(raw) > 0 {
		text := interpolateEnv(string(raw))
		text = stripJSONC(text)
		if err := json.Unmarshal([]byte(text), &cfg); err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
	}
	// An explicit `"opencode": null` in the file would otherwise wipe the
	// defaults and panic below.
	if cfg.Opencode == nil {
		cfg.Opencode = defaultConfig().Opencode
	}

	// Env overrides file values when present.
	if v := os.Getenv("FEISHU_APP_ID"); v != "" {
		cfg.Feishu.AppID = v
	}
	if v := os.Getenv("FEISHU_APP_SECRET"); v != "" {
		cfg.Feishu.AppSecret = v
	}
	if v := os.Getenv("FEISHU_VERIFICATION_TOKEN"); v != "" {
		cfg.Feishu.VerificationToken = v
	}
	if v := os.Getenv("FEISHU_ENCRYPT_KEY"); v != "" {
		cfg.Feishu.EncryptKey = v
	}
	if v := os.Getenv("FEISHU_WEBHOOK_PORT"); v != "" {
		if p, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && p > 0 {
			cfg.Feishu.WebhookPort = p
		}
	}
	if v := os.Getenv("OPENCODE_SERVER_URL"); v != "" {
		cfg.Opencode.URL = v
	}
	if v := os.Getenv("OPENCODE_SERVER_USERNAME"); v != "" {
		cfg.Opencode.Username = v
	}
	if v := os.Getenv("OPENCODE_SERVER_PASSWORD"); v != "" {
		cfg.Opencode.Password = v
	}
	if v := os.Getenv("OPENCODE_CWD"); v != "" {
		cfg.Opencode.CWD = v
	}
	// Unlike the other overrides, an explicit `feishu` value must be able to
	// switch a config file that says "lark" back to the domestic endpoints.
	switch d := strings.ToLower(strings.TrimSpace(os.Getenv("FEISHU_DOMAIN"))); d {
	case "lark", "international":
		cfg.Feishu.Domain = types.DomainLark
	case "feishu", "cn":
		cfg.Feishu.Domain = types.DomainFeishu
	}

	// Derive the server's listening port from the URL when no explicit args
	// were configured — otherwise a config copied from the example (5096)
	// would start the server on 4096 and ping 5096 forever.
	if cfg.Opencode.Server == nil {
		cfg.Opencode.Server = &OpencodeServerConfig{Command: "opencode"}
	}
	if cfg.Opencode.Server.Command == "" {
		cfg.Opencode.Server.Command = "opencode"
	}
	if len(cfg.Opencode.Server.Args) == 0 {
		port := serverPortFromURL(cfg.Opencode.URL)
		if port == "" {
			port = "4096"
		}
		cfg.Opencode.Server.Args = []string{"serve", "--port", port, "--hostname", "0.0.0.0"}
	}
	if cfg.Progress == nil {
		cfg.Progress = &ProgressConfig{DebounceMs: 500, MaxDebounceMs: 3000}
	}
	// Only fill in the zero value (unset); a negative value is a config error
	// and must reach Validate instead of being silently replaced.
	if cfg.Feishu.WebhookPort == 0 {
		cfg.Feishu.WebhookPort = 3000
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}
