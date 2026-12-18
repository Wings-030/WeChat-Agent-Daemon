package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration wraps time.Duration with clean YAML string serialization.
type Duration time.Duration

// Std returns the underlying time.Duration value.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

// MarshalYAML encodes the duration as a Go duration string.
func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

// UnmarshalYAML decodes a duration string (or "0") into Duration.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode {
		return fmt.Errorf("duration must be a scalar string, got kind %d", value.Kind)
	}
	raw := strings.TrimSpace(value.Value)
	if raw == "" || raw == "0" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}

var immutableCredentialDenylist = []string{
	"/opt/wechat-native/*token*",
	"api-token",
	"/root/.gemini/*oauth*",
	"*antigravity-oauth-token*",
}

// Config holds the complete runtime configuration for wxagd.
type Config struct {
	Daemon      DaemonConfig      `yaml:"daemon"`
	Admins      AdminsConfig      `yaml:"admins"`
	Channels    ChannelsConfig    `yaml:"channels"`
	Runtime     RuntimeConfig     `yaml:"runtime"`
	Persona     PersonaConfig     `yaml:"persona"`
	Security    SecurityConfig    `yaml:"security"`
	Access      AccessConfig      `yaml:"access"`
	Pipeline    PipelineConfig    `yaml:"pipeline"`
	Peripherals PeripheralsConfig `yaml:"peripherals"`
	WebUI       WebUIConfig       `yaml:"webui"`
	MCP         MCPConfig         `yaml:"mcp"`
}

// DaemonConfig controls process paths, logging, and global pause state.
type DaemonConfig struct {
	BackupInterval  Duration `yaml:"backup_interval"`
	DataDir         string   `yaml:"data_dir"`
	DBPath          string   `yaml:"db_path"`
	MemoryDBPath    string   `yaml:"memory_db_path"`
	MediaSandboxDir string   `yaml:"media_sandbox_dir"`
	LogLevel        string   `yaml:"log_level"`
	LogFormat       string   `yaml:"log_format"`
	Paused          bool     `yaml:"paused"`
}

// AdminsConfig lists administrator IDs per channel.
type AdminsConfig struct {
	MemoryOwner [4]string `yaml:"memory_owner,omitempty"`
	NativeIDs   []string  `yaml:"native_ids"`
	WeixinOCIDs []string  `yaml:"weixinoc_ids,omitempty"`
}

// ChannelsConfig configures WeChat transport adapters.
type ChannelsConfig struct {
	Native   NativeChannelConfig   `yaml:"native"`
	WeixinOC WeixinOCChannelConfig `yaml:"weixinoc"`
}

// NativeChannelConfig configures the agent-wechat-native adapter.
type NativeChannelConfig struct {
	Enabled        bool     `yaml:"enabled"`
	BaseURL        string   `yaml:"base_url"`
	Token          string   `yaml:"token"`
	AccountID      string   `yaml:"account_id"`
	ConsumerID     string   `yaml:"consumer_id"`
	SSEIdleTimeout Duration `yaml:"sse_idle_timeout"`
	EventWindow    Duration `yaml:"event_window"`
}

// WeixinOCChannelConfig configures the ilinkai long-polling adapter.
type WeixinOCChannelConfig struct {
	Enabled     bool     `yaml:"enabled"`
	BaseURL     string   `yaml:"base_url"`
	CDNBaseURL  string   `yaml:"cdn_base_url"`
	BotToken    string   `yaml:"bot_token"`
	BotID       string   `yaml:"bot_id"`
	PollTimeout Duration `yaml:"poll_timeout"`
}

// RuntimeConfig configures the Agent CLI runtime manager.
type RuntimeConfig struct {
	DefaultEngine         string    `yaml:"default_engine"`
	GlobalConcurrency     int       `yaml:"global_concurrency"`
	TurnTimeout           Duration  `yaml:"turn_timeout"`
	IdleProcessTTL        Duration  `yaml:"idle_process_ttl"`
	ColdStartHistoryLimit int       `yaml:"cold_start_history_limit"`
	Agy                   AgyConfig `yaml:"agy"`
}

// AgyConfig configures Antigravity CLI process isolation and paths.
type AgyConfig struct {
	ChatModels           map[string]string `yaml:"chat_models"`
	BinaryPath           string            `yaml:"binary_path"`
	DefaultModel         string            `yaml:"default_model"`
	PublicGeminiDir      string            `yaml:"public_gemini_dir"`
	PublicAppDataDir     string            `yaml:"public_app_data_dir"`
	PublicSandboxCWD     string            `yaml:"public_sandbox_cwd"`
	AdminGeminiDir       string            `yaml:"admin_gemini_dir"`
	AdminAppDataDir      string            `yaml:"admin_app_data_dir"`
	AdminCWD             string            `yaml:"admin_cwd"`
	ImageOutputAllowlist []string          `yaml:"image_output_allowlist"`
}

// PersonaConfig defines the single global Gemini persona prompt.
type PersonaConfig struct {
	SystemPrompt string `yaml:"system_prompt"`
}

// SecurityConfig defines rate limits and host-enforced credential denylist patterns.
type SecurityConfig struct {
	ScheduleChats             []string `yaml:"schedule_chats"`
	PublicRateLimitPerMin     int      `yaml:"public_rate_limit_per_min"`
	ImageGenRateLimitPerHour  int      `yaml:"image_gen_rate_limit_per_hour"`
	CredentialDenylistPattern []string `yaml:"credential_denylist_patterns"`
}

// EffectiveCredentialDenylist returns immutable built-in credential denylist
// patterns combined with any additional user-configured patterns.
func (s SecurityConfig) EffectiveCredentialDenylist() []string {
	out := make([]string, 0, len(immutableCredentialDenylist)+len(s.CredentialDenylistPattern))
	seen := make(map[string]struct{}, len(immutableCredentialDenylist)+len(s.CredentialDenylistPattern))
	for _, p := range immutableCredentialDenylist {
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, p := range s.CredentialDenylistPattern {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

// AccessConfig controls DM and group chat admission rules.
type AccessConfig struct {
	ChaseBot         map[string][]string    `yaml:"chase_bot"`
	DMMode           string                 `yaml:"dm_mode"`
	DMWhitelist      []string               `yaml:"dm_whitelist"`
	GroupReply       string                 `yaml:"group_reply"`
	GroupReplies     map[string]string      `yaml:"group_replies"`
	GroupMode        string                 `yaml:"group_mode"`
	GroupScope       string                 `yaml:"group_scope,omitempty"`
	GroupWhitelist   []string               `yaml:"group_whitelist"`
	WakePrefixes     []string               `yaml:"wake_prefixes"`
	ProbabilityReply ProbabilityReplyConfig `yaml:"probability_reply"`
}

// ProbabilityReplyConfig configures group probabilistic interjection.
type ProbabilityReplyConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Probability   float64  `yaml:"probability"`
	Cooldown      Duration `yaml:"cooldown"`
	AllowedGroups []string `yaml:"allowed_groups"`
}

// PipelineConfig controls debounce and humanization output settings.
type PipelineConfig struct {
	Commands             map[string]string `yaml:"commands"`
	Presets              map[string]string `yaml:"presets"`
	MergeAlbum           bool              `yaml:"merge_album"`
	ReadReceipt          string            `yaml:"read_receipt"`
	Typing               bool              `yaml:"typing"`
	IdleReview           Duration          `yaml:"idle_review"`
	MemoryDMRounds       int               `yaml:"memory_dm_rounds"`
	MemoryGroupMessages  int               `yaml:"memory_group_messages"`
	GroupContextMinutes  int               `yaml:"group_context_minutes"`
	GroupContextLimit    int               `yaml:"group_context_limit"`
	GroupContextMaxChars int               `yaml:"group_context_max_chars"`
	DebounceWindow       Duration          `yaml:"debounce_window"`
	MaxBubbles           int               `yaml:"max_bubbles"`
	LongTextThreshold    int               `yaml:"long_text_threshold"`
	StripMarkdown        bool              `yaml:"strip_markdown"`
	StripTrailingPeriod  bool              `yaml:"strip_trailing_period"`
	DelayLogBase         float64           `yaml:"delay_log_base"`
	DelayMin             Duration          `yaml:"delay_min"`
	DelayMax             Duration          `yaml:"delay_max"`
	DelayJitterRatio     float64           `yaml:"delay_jitter_ratio"`
}

// PeripheralsConfig configures optional external HTTP helper services.
type PeripheralsConfig struct {
	STT       PeripheralHTTPConfig `yaml:"stt"`
	Embedding PeripheralHTTPConfig `yaml:"embedding"`
	TTS       TTSConfig            `yaml:"tts"`
}

// PeripheralHTTPConfig configures an OpenAI-compatible HTTP peripheral.
type PeripheralHTTPConfig struct {
	Enabled bool     `yaml:"enabled"`
	BaseURL string   `yaml:"base_url"`
	APIKey  string   `yaml:"api_key"`
	Model   string   `yaml:"model"`
	Timeout Duration `yaml:"timeout"`
}

// TTSConfig configures Fish Audio outbound voice synthesis and guardrails.
type TTSConfig struct {
	Enabled     bool     `yaml:"enabled"`
	BaseURL     string   `yaml:"base_url"`
	APIKey      string   `yaml:"api_key"`
	Model       string   `yaml:"model"`
	ReferenceID string   `yaml:"reference_id"`
	Timeout     Duration `yaml:"timeout"`
	MaxChars    int      `yaml:"max_chars"`
	Cooldown    Duration `yaml:"cooldown"`
	DailyLimit  int      `yaml:"daily_limit"`
}

// WebUIConfig configures the embedded Chinese admin web console.
type WebUIConfig struct {
	Enabled           bool   `yaml:"enabled"`
	ListenAddr        string `yaml:"listen_addr"`
	AdminUsername     string `yaml:"admin_username"`
	AdminPasswordHash string `yaml:"admin_password_hash,omitempty"`
	AdminToken        string `yaml:"admin_token,omitempty"` // Legacy YAML only. Never accepted for authentication.
}

// MCPConfig configures the local MCP server endpoint.
type MCPConfig struct {
	ListenAddr string `yaml:"listen_addr"`
}

// Default returns a Config populated with safe Stage 1 defaults.
func Default() *Config {
	return &Config{
		Daemon: DaemonConfig{
			DataDir:   "./data",
			LogLevel:  "info",
			LogFormat: "json",
		},
		Channels: ChannelsConfig{
			Native: NativeChannelConfig{
				Enabled:        false,
				BaseURL:        "http://127.0.0.1:6174",
				ConsumerID:     "wxagd",
				SSEIdleTimeout: Duration(45 * time.Second),
				EventWindow:    Duration(24 * time.Hour),
			},
			WeixinOC: WeixinOCChannelConfig{
				Enabled:     false,
				BaseURL:     "https://ilinkai.weixin.qq.com",
				CDNBaseURL:  "https://novac2c.cdn.weixin.qq.com/c2c",
				PollTimeout: Duration(40 * time.Second),
			},
		},
		Runtime: RuntimeConfig{
			DefaultEngine:         "agy",
			GlobalConcurrency:     5,
			TurnTimeout:           Duration(3 * time.Minute),
			IdleProcessTTL:        Duration(15 * time.Minute),
			ColdStartHistoryLimit: 20,
			Agy: AgyConfig{
				BinaryPath:       "/root/.local/bin/agy",
				DefaultModel:     "gemini-4-neon-high",
				PublicAppDataDir: "wxagd-public",
				AdminGeminiDir:   "/root/.gemini",
				AdminAppDataDir:  "antigravity-cli",
				AdminCWD:         "/root",
			},
		},
		Security: SecurityConfig{
			PublicRateLimitPerMin:    12,
			ImageGenRateLimitPerHour: 6,
		},
		Access: AccessConfig{
			DMMode:     "whitelist",
			GroupReply: "quote", GroupReplies: map[string]string{}, GroupMode: "mention_or_prefix",
			ProbabilityReply: ProbabilityReplyConfig{
				Enabled:     false,
				Probability: 0.15,
				Cooldown:    Duration(3 * time.Minute),
			},
		},
		Pipeline: PipelineConfig{
			MergeAlbum: true, ReadReceipt: "never", Typing: true,
			GroupContextMinutes:  30,
			GroupContextLimit:    30,
			GroupContextMaxChars: 4000,
			DebounceWindow:       Duration(3 * time.Second),
			MaxBubbles:           4,
			LongTextThreshold:    250,
			StripMarkdown:        true,
			DelayLogBase:         2.0,
			DelayMin:             Duration(400 * time.Millisecond),
			DelayMax:             Duration(3500 * time.Millisecond),
			DelayJitterRatio:     0.2,
		},
		Peripherals: PeripheralsConfig{
			STT: PeripheralHTTPConfig{
				Enabled: false,
				BaseURL: "https://api.siliconflow.cn/v1",
				Model:   "FunAudioLLM/SenseVoiceSmall",
				Timeout: Duration(20 * time.Second),
			},
			Embedding: PeripheralHTTPConfig{
				Enabled: false,
				BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
				Model:   "text-embedding-v3",
				Timeout: Duration(5 * time.Second),
			},
			TTS: TTSConfig{
				Enabled:    false,
				BaseURL:    "https://api.fish.audio",
				Model:      "s3-pro",
				Timeout:    Duration(20 * time.Second),
				MaxChars:   100,
				Cooldown:   Duration(60 * time.Second),
				DailyLimit: 30,
			},
		},
		WebUI: WebUIConfig{
			AdminUsername: "admin",
			Enabled:       true,
			ListenAddr:    "127.0.0.1:8765",
		},
		MCP: MCPConfig{
			ListenAddr: "127.0.0.1:8766",
		},
	}
}

// ApplyDefaults populates derived filesystem paths when omitted.
func (c *Config) ApplyDefaults() {
	if c.WebUI.AdminUsername == "" {
		c.WebUI.AdminUsername = "admin"
	}
	if strings.TrimSpace(c.Daemon.DataDir) == "" {
		c.Daemon.DataDir = "./data"
	}
	dataDir := c.Daemon.DataDir
	if strings.TrimSpace(c.Daemon.DBPath) == "" {
		c.Daemon.DBPath = filepath.Join(dataDir, "wxagd.db")
	}
	if strings.TrimSpace(c.Daemon.MemoryDBPath) == "" {
		c.Daemon.MemoryDBPath = filepath.Join(dataDir, "memory.db")
	}
	if strings.TrimSpace(c.Daemon.MediaSandboxDir) == "" {
		c.Daemon.MediaSandboxDir = filepath.Join(dataDir, "media-sandbox")
	}
	if strings.TrimSpace(c.Runtime.Agy.PublicGeminiDir) == "" {
		c.Runtime.Agy.PublicGeminiDir = filepath.Join(dataDir, "agy-public-gemini")
	}
	if strings.TrimSpace(c.Runtime.Agy.PublicSandboxCWD) == "" {
		c.Runtime.Agy.PublicSandboxCWD = filepath.Join(dataDir, "sandbox-empty")
	}
	// Resolve paths before the CLI switches into its isolated working directory.
	agy := &c.Runtime.Agy
	paths := []*string{&agy.PublicGeminiDir, &agy.AdminGeminiDir, &agy.PublicSandboxCWD, &agy.AdminCWD, &c.Daemon.MediaSandboxDir}
	for i := range agy.ImageOutputAllowlist {
		paths = append(paths, &agy.ImageOutputAllowlist[i])
	}
	for _, p := range paths {
		if strings.TrimSpace(*p) != "" {
			if abs, err := filepath.Abs(*p); err == nil {
				*p = abs
			}
		}
	}
}

// Load reads, decodes (strictly rejecting unknown fields), defaults, and
// validates a YAML configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data)
}

// Parse decodes YAML bytes into a validated Config.
func Parse(data []byte) (*Config, error) {
	cfg := Default()
	if len(bytes.TrimSpace(data)) > 0 {
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("decode config yaml: %w", err)
		}
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

// Secrets returns all configured non-empty secret tokens and API keys.
func (c *Config) Secrets() []string {
	candidates := []string{
		c.Channels.Native.NativeToken(),
		c.Channels.WeixinOC.BotToken,
		c.Peripherals.STT.APIKey,
		c.Peripherals.Embedding.APIKey,
		c.Peripherals.TTS.APIKey,
		c.WebUI.AdminToken,
		c.WebUI.AdminPasswordHash,
	}
	out := make([]string, 0, len(candidates))
	for _, s := range candidates {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Validate verifies configuration invariants and safety boundaries.
func (c *Config) Validate() error {
	var errs []error
	if d := time.Duration(c.Daemon.BackupInterval); d != 0 && d < time.Hour {
		errs = append(errs, errors.New("daemon.backup_interval must be zero or at least 1h"))
	}
	if d := time.Duration(c.Pipeline.IdleReview); d != 0 && d < 5*time.Minute {
		errs = append(errs, errors.New("pipeline.idle_review must be zero or at least 5m"))
	}
	for name, reply := range c.Pipeline.Commands {
		if len(name) < 2 || !strings.HasPrefix(name, "/") || strings.ContainsAny(name, " =\t\r\n") || strings.ToLower(name) != name || strings.TrimSpace(reply) == "" || strings.ContainsAny(reply, "\r\n") {
			errs = append(errs, errors.New("pipeline.commands requires lowercase /commands and single-line replies"))
		}
		if IsBuiltinCommand(name) {
			errs = append(errs, errors.New("cannot replace built-in commands"))
		}
	}
	for name, prompt := range c.Pipeline.Presets {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "=\r\n") || strings.TrimSpace(prompt) == "" || strings.ContainsAny(prompt, "\r\n") {
			errs = append(errs, errors.New("invalid proactive preset"))
		}
	}

	if strings.TrimSpace(c.Daemon.DataDir) == "" {
		errs = append(errs, errors.New("daemon.data_dir must not be empty"))
	}
	switch strings.ToLower(strings.TrimSpace(c.Daemon.LogLevel)) {
	case "debug", "info", "warn", "warning", "error":
	default:
		errs = append(errs, fmt.Errorf("daemon.log_level %q must be one of debug, info, warn, error", c.Daemon.LogLevel))
	}
	switch strings.ToLower(strings.TrimSpace(c.Daemon.LogFormat)) {
	case "json", "text":
	default:
		errs = append(errs, fmt.Errorf("daemon.log_format %q must be json or text", c.Daemon.LogFormat))
	}

	if c.Channels.Native.Enabled {
		if err := c.Channels.Native.ValidateEndpoint(); err != nil {
			errs = append(errs, err)
		}
		if !c.Channels.Native.UsesLocalToken() && strings.TrimSpace(c.Channels.Native.Token) == "" {
			errs = append(errs, errors.New("channels.native.token is required when native channel is enabled"))
		}
		if strings.TrimSpace(c.Channels.Native.AccountID) == "" {
			errs = append(errs, errors.New("channels.native.account_id is required when native channel is enabled"))
		}
		if c.Channels.Native.SSEIdleTimeout <= 0 {
			errs = append(errs, errors.New("channels.native.sse_idle_timeout must be > 0"))
		}
		if c.Channels.Native.EventWindow <= 0 {
			errs = append(errs, errors.New("channels.native.event_window must be > 0"))
		}
	}

	if c.Channels.WeixinOC.Enabled {
		if err := validateEndpointURL("channels.weixinoc.base_url", c.Channels.WeixinOC.BaseURL, true); err != nil {
			errs = append(errs, err)
		}
		if err := validateEndpointURL("channels.weixinoc.cdn_base_url", c.Channels.WeixinOC.CDNBaseURL, true); err != nil {
			errs = append(errs, err)
		}
		if c.Channels.WeixinOC.PollTimeout <= 0 {
			errs = append(errs, errors.New("channels.weixinoc.poll_timeout must be > 0"))
		}
	}

	if strings.TrimSpace(c.Runtime.DefaultEngine) != "agy" {
		errs = append(errs, fmt.Errorf("runtime.default_engine %q is unsupported in current stage; only \"agy\" is active", c.Runtime.DefaultEngine))
	}
	for key, model := range c.Runtime.Agy.ChatModels {
		ch, id, _ := strings.Cut(key, ":")
		if (ch != "native" && ch != "weixinoc") || strings.TrimSpace(id) == "" || strings.TrimSpace(model) == "" || strings.ContainsAny(model, " \t\n\r") {
			errs = append(errs, errors.New("runtime.agy.chat_models expects channel:chat and a model ID"))
		}
	}
	if c.Runtime.GlobalConcurrency < 1 {
		errs = append(errs, errors.New("runtime.global_concurrency must be >= 1"))
	}
	if c.Runtime.TurnTimeout <= 0 {
		errs = append(errs, errors.New("runtime.turn_timeout must be > 0"))
	}
	if c.Runtime.IdleProcessTTL < 0 {
		errs = append(errs, errors.New("runtime.idle_process_ttl must be >= 0"))
	}
	if c.Runtime.ColdStartHistoryLimit < 0 {
		errs = append(errs, errors.New("runtime.cold_start_history_limit must be >= 0"))
	}

	agy := c.Runtime.Agy
	if strings.TrimSpace(agy.BinaryPath) == "" {
		errs = append(errs, errors.New("runtime.agy.binary_path must not be empty"))
	}
	pubApp := strings.TrimSpace(agy.PublicAppDataDir)
	admApp := strings.TrimSpace(agy.AdminAppDataDir)
	pubGem := strings.TrimSpace(agy.PublicGeminiDir)
	admGem := strings.TrimSpace(agy.AdminGeminiDir)
	if pubApp == "" {
		errs = append(errs, errors.New("runtime.agy.public_app_data_dir must not be empty"))
	}
	if admApp == "" {
		errs = append(errs, errors.New("runtime.agy.admin_app_data_dir must not be empty"))
	}
	if pubGem == "" {
		errs = append(errs, errors.New("runtime.agy.public_gemini_dir must not be empty"))
	}
	if admGem == "" {
		errs = append(errs, errors.New("runtime.agy.admin_gemini_dir must not be empty"))
	}
	if strings.TrimSpace(agy.PublicSandboxCWD) == "" {
		errs = append(errs, errors.New("runtime.agy.public_sandbox_cwd must not be empty"))
	}
	if pubApp == "antigravity-cli" {
		errs = append(errs, errors.New("runtime.agy.public_app_data_dir must not be \"antigravity-cli\" to avoid polluting interactive /resume"))
	}
	if pubApp != "" && admApp != "" && pubApp == admApp {
		errs = append(errs, errors.New("runtime.agy.public_app_data_dir and admin_app_data_dir must be distinct"))
	}
	if pubGem != "" && admGem != "" && filepath.Clean(pubGem) == filepath.Clean(admGem) {
		errs = append(errs, errors.New("runtime.agy.public_gemini_dir and admin_gemini_dir must be distinct"))
	}

	switch c.Access.DMMode {
	case "whitelist", "open", "disabled":
	default:
		errs = append(errs, fmt.Errorf("access.dm_mode %q must be one of whitelist, open, disabled", c.Access.DMMode))
	}
	if c.Access.GroupReply != "quote" && c.Access.GroupReply != "mention" {
		errs = append(errs, errors.New("access.group_reply must be quote or mention"))
	}
	for group, mode := range c.Access.GroupReplies {
		if !strings.HasSuffix(group, "@chatroom") || strings.TrimSpace(group) != group || mode != "quote" && mode != "mention" {
			errs = append(errs, errors.New("access.group_replies requires group IDs and quote or mention"))
		}
	}
	switch c.Access.GroupScope {
	case "", "all", "selected":
	default:
		errs = append(errs, errors.New("access.group_scope must be all or selected"))
	}
	switch c.Access.GroupMode {
	case "mention_or_prefix", "probability", "disabled":
	default:
		errs = append(errs, fmt.Errorf("access.group_mode %q must be one of mention_or_prefix, probability, disabled", c.Access.GroupMode))
	}
	if c.Access.ProbabilityReply.Probability < 0 || c.Access.ProbabilityReply.Probability > 1 {
		errs = append(errs, errors.New("access.probability_reply.probability must be within [0, 1]"))
	}
	if c.Access.ProbabilityReply.Cooldown < 0 {
		errs = append(errs, errors.New("access.probability_reply.cooldown must be >= 0"))
	}

	if c.Pipeline.ReadReceipt != "never" && c.Pipeline.ReadReceipt != "on_inbound" {
		errs = append(errs, errors.New("pipeline.read_receipt must be never or on_inbound"))
	}
	for group, users := range c.Access.ChaseBot {
		if !strings.HasSuffix(group, "@chatroom") || len(users) == 0 {
			errs = append(errs, errors.New("access.chase_bot requires a group and sender IDs"))
		}
	}
	if v := c.Pipeline.GroupContextMinutes; v < 1 || v > 10080 {
		errs = append(errs, errors.New("群聊回看时间应为 1 至 10080 分钟"))
	}
	if v := c.Pipeline.GroupContextLimit; v < 1 || v > 200 {
		errs = append(errs, errors.New("群聊回看条数应为 1 至 200 条"))
	}
	if v := c.Pipeline.GroupContextMaxChars; v < 1 || v > 50000 {
		errs = append(errs, errors.New("群聊背景总字数应为 1 至 50000 字符"))
	}
	if c.Pipeline.DebounceWindow < 0 {
		errs = append(errs, errors.New("pipeline.debounce_window must be >= 0"))
	}
	if c.Pipeline.MaxBubbles < 1 {
		errs = append(errs, errors.New("pipeline.max_bubbles must be >= 1"))
	}
	if c.Pipeline.LongTextThreshold < 1 {
		errs = append(errs, errors.New("pipeline.long_text_threshold must be >= 1"))
	}
	if c.Pipeline.DelayLogBase <= 1.0 {
		errs = append(errs, errors.New("pipeline.delay_log_base must be > 1.0"))
	}
	if c.Pipeline.DelayMin < 0 {
		errs = append(errs, errors.New("pipeline.delay_min must be >= 0"))
	}
	if c.Pipeline.DelayMax < c.Pipeline.DelayMin {
		errs = append(errs, errors.New("pipeline.delay_max must be >= pipeline.delay_min"))
	}
	if c.Pipeline.DelayJitterRatio < 0 || c.Pipeline.DelayJitterRatio > 0.5 {
		errs = append(errs, errors.New("pipeline.delay_jitter_ratio must be within [0, 0.5]"))
	}

	validateHTTPPeripheral(&errs, "peripherals.stt", c.Peripherals.STT)
	validateHTTPPeripheral(&errs, "peripherals.embedding", c.Peripherals.Embedding)
	if c.Peripherals.TTS.Enabled {
		if err := validateEndpointURL("peripherals.tts.base_url", c.Peripherals.TTS.BaseURL, false); err != nil {
			errs = append(errs, err)
		}
		if strings.TrimSpace(c.Peripherals.TTS.APIKey) == "" {
			errs = append(errs, errors.New("peripherals.tts.api_key is required when enabled"))
		}
		if strings.TrimSpace(c.Peripherals.TTS.ReferenceID) == "" {
			errs = append(errs, errors.New("peripherals.tts.reference_id is required when enabled"))
		}
		if strings.TrimSpace(c.Peripherals.TTS.Model) == "" {
			errs = append(errs, errors.New("peripherals.tts.model is required when enabled"))
		}
		if c.Peripherals.TTS.Timeout <= 0 {
			errs = append(errs, errors.New("peripherals.tts.timeout must be > 0"))
		}
		if c.Peripherals.TTS.MaxChars < 1 {
			errs = append(errs, errors.New("peripherals.tts.max_chars must be >= 1"))
		}
		if c.Peripherals.TTS.DailyLimit < 1 {
			errs = append(errs, errors.New("peripherals.tts.daily_limit must be >= 1"))
		}
		if c.Peripherals.TTS.Cooldown < 0 {
			errs = append(errs, errors.New("peripherals.tts.cooldown must be >= 0"))
		}
	}

	if c.WebUI.Enabled && strings.TrimSpace(c.WebUI.ListenAddr) == "" {
		errs = append(errs, errors.New("webui.listen_addr must not be empty when webui is enabled"))
	}
	if strings.TrimSpace(c.MCP.ListenAddr) == "" {
		errs = append(errs, errors.New("mcp.listen_addr must not be empty"))
	}

	return errors.Join(errs...)
}

func validateHTTPPeripheral(errs *[]error, prefix string, p PeripheralHTTPConfig) {
	if !p.Enabled {
		return
	}
	if err := validateEndpointURL(prefix+".base_url", p.BaseURL, false); err != nil {
		*errs = append(*errs, err)
	}
	if strings.TrimSpace(p.APIKey) == "" {
		*errs = append(*errs, fmt.Errorf("%s.api_key is required when enabled", prefix))
	}
	if strings.TrimSpace(p.Model) == "" {
		*errs = append(*errs, fmt.Errorf("%s.model is required when enabled", prefix))
	}
	if p.Timeout <= 0 {
		*errs = append(*errs, fmt.Errorf("%s.timeout must be > 0", prefix))
	}
}

func (c NativeChannelConfig) ValidateEndpoint() error {
	return validateEndpointURL("channels.native.base_url", c.BaseURL, true)
}

func validateEndpointURL(field, raw string, requireLoopbackForHTTP bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", field, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("%s scheme %q must be http or https", field, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%s must contain a hostname", field)
	}
	if requireLoopbackForHTTP && scheme == "http" && !isLoopbackHost(host) {
		return fmt.Errorf("%s using plain http must target a loopback address, got %q", field, host)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (a AgyConfig) ModelFor(channel, chat string) string {
	if model := a.ChatModels[channel+":"+chat]; model != "" {
		return model
	}
	return a.DefaultModel
}

// Interjects preserves the legacy mode until the first edit of the switch.
func (a AccessConfig) Interjects() bool {
	return a.GroupMode != "disabled" && (a.ProbabilityReply.Enabled || a.GroupMode == "probability")
}

func (a AccessConfig) AllowsGroup(chat string) bool {
	if a.GroupMode == "disabled" {
		return false
	}
	if a.GroupScope == "all" || a.GroupScope == "" && len(a.GroupWhitelist) == 0 {
		return true
	}
	for _, id := range a.GroupWhitelist {
		if strings.TrimSpace(id) == chat {
			return true
		}
	}
	return false
}
