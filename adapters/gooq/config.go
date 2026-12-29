package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

const (
	adapterName = "gooq"
	version     = "1.0.0"

	defaultSignTokenEnv = "GOOQ_SIGN_TOKEN"

	profileLinux39038 = "linux"
	profileLinux46494 = "linux-46494"
	profileLinux54395 = "linux-54395"
	profileMac52892   = "mac"
	profileMac52194   = "mac-52194"

	formatGooqV1   = "gooq-v1"
	formatCompatV2 = "compat-v2"
	formatLegacy   = "legacy"
)

var (
	validProfiles = map[string]struct{}{
		"linux":           {},
		"linux-39038":     {},
		profileLinux46494: {},
		profileLinux54395: {},
		"mac":             {},
		"mac-52892":       {},
		profileMac52194:   {},
	}
	validFormats = map[string]struct{}{
		formatGooqV1:   {},
		formatCompatV2: {},
		formatLegacy:   {},
	}
)

// InstanceConfig is one QQ account owned by the gooq adapter.
type InstanceConfig struct {
	Name          string `json:"name"`
	Uin           int64  `json:"uin"`
	App           string `json:"app"`
	SessionPath   string `json:"session_path"`
	DeviceName    string `json:"device_name"`
	SignURL       string `json:"sign_url"`
	SignToken     string `json:"sign_token"`
	SignTokenFile string `json:"sign_token_file"`
	SignTokenEnv  string `json:"sign_token_env"`
	SignFormat    string `json:"sign_format"`
	Preload       bool   `json:"preload"`

	SessionRenewal             bool  `json:"session_renewal"`
	RenewalIntervalSeconds     int64 `json:"renewal_interval_seconds"`
	RenewalJitterSeconds       int64 `json:"renewal_jitter_seconds"`
	RenewalDrainTimeoutSeconds int64 `json:"renewal_drain_timeout_seconds"`
	RenewalTimeoutSeconds      int64 `json:"renewal_timeout_seconds"`
	VerificationTimeoutSeconds int64 `json:"verification_timeout_seconds"`

	Reconnect                   *bool `json:"reconnect"`
	ReconnectIntervalSeconds    int64 `json:"reconnect_interval_seconds"`
	ReconnectMaxIntervalSeconds int64 `json:"reconnect_max_interval_seconds"`

	DownloadInboundMedia bool   `json:"download_inbound_media"`
	MediaDir             string `json:"media_dir"`
	MaxMediaBytes        int64  `json:"max_media_bytes"`
}

func (c InstanceConfig) reconnectMaxInterval() int64 {
	if c.ReconnectMaxIntervalSeconds <= 0 {
		return 30
	}
	return c.ReconnectMaxIntervalSeconds
}

func (c InstanceConfig) maxMediaBytes() int64 {
	if c.MaxMediaBytes <= 0 {
		return 20 << 20
	}
	return c.MaxMediaBytes
}

func (c InstanceConfig) reconnectEnabled() bool {
	return c.Reconnect == nil || *c.Reconnect
}

func (c InstanceConfig) reconnectInterval() int64 {
	if c.ReconnectIntervalSeconds <= 0 {
		return 3
	}
	return c.ReconnectIntervalSeconds
}

// parseConfigPayload accepts the adapter's map ({"instances":[...]}), a bare
// instances array, or an envelope that wraps the map in "config"/"gooq" so
// host versions with slightly different adapter.start payload shapes work.
func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("gooq: config.adapters.gooq.instances is required")
	}
	if trimmed[0] == '[' {
		var instances []InstanceConfig
		if err := json.Unmarshal([]byte(trimmed), &instances); err != nil {
			return nil, fmt.Errorf("gooq: bad config: %w", err)
		}
		encoded, _ := json.Marshal(map[string]any{"instances": instances})
		raw := map[string]any{}
		_ = json.Unmarshal(encoded, &raw)
		return parseConfig(raw)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, fmt.Errorf("gooq: bad config: %w", err)
	}
	if _, ok := raw["instances"]; !ok {
		if cfg, ok := raw["config"].(map[string]any); ok {
			if _, ok := cfg["instances"]; ok {
				return parseConfig(cfg)
			}
		}
		if g, ok := raw["gooq"].(map[string]any); ok {
			return parseConfig(g)
		}
		if adapters, ok := raw["adapters"].(map[string]any); ok {
			if g, ok := adapters["gooq"].(map[string]any); ok {
				return parseConfig(g)
			}
		}
	}
	return parseConfig(raw)
}

// parseConfig decodes, defaults and validates config.adapters.gooq.
func parseConfig(raw map[string]any) ([]InstanceConfig, error) {
	if len(raw) == 0 {
		return nil, errors.New("gooq: config.adapters.gooq.instances is required")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("gooq: bad config: %w", err)
	}
	var cfg struct {
		Instances []InstanceConfig `json:"instances"`
	}
	if err := json.Unmarshal(encoded, &cfg); err != nil {
		return nil, fmt.Errorf("gooq: bad config: %w", err)
	}
	if len(cfg.Instances) == 0 {
		return nil, errors.New("gooq: config.adapters.gooq.instances is required")
	}
	seen := map[string]int{}
	for i := range cfg.Instances {
		normalizeInstance(&cfg.Instances[i])
		if err := validateInstance(cfg.Instances[i], i, seen); err != nil {
			return nil, err
		}
	}
	return cfg.Instances, nil
}

func normalizeInstance(c *InstanceConfig) {
	c.Name = strings.TrimSpace(c.Name)
	c.SignURL = strings.TrimSpace(c.SignURL)
	c.SignToken = strings.TrimSpace(c.SignToken)
	c.SignTokenFile = strings.TrimSpace(c.SignTokenFile)
	c.SignTokenEnv = strings.TrimSpace(c.SignTokenEnv)
	c.SessionPath = strings.TrimSpace(c.SessionPath)
	c.DeviceName = strings.TrimSpace(c.DeviceName)
	c.App = strings.ToLower(strings.TrimSpace(c.App))
	c.SignFormat = strings.ToLower(strings.TrimSpace(c.SignFormat))
	if c.App == "" {
		c.App = profileLinux39038
	}
	if c.SignFormat == "" {
		c.SignFormat = formatGooqV1
	}
	if c.SignTokenEnv == "" {
		c.SignTokenEnv = defaultSignTokenEnv
	}
	if c.ReconnectIntervalSeconds <= 0 {
		c.ReconnectIntervalSeconds = 3
	}
	c.MediaDir = strings.TrimSpace(c.MediaDir)
}

func validateInstance(c InstanceConfig, index int, seen map[string]int) error {
	prefix := fmt.Sprintf("gooq: instances[%d]", index)
	if c.Name == "" {
		return fmt.Errorf("%s.name is required", prefix)
	}
	if err := validateInstanceName(c.Name); err != nil {
		return fmt.Errorf("%s.name: %w", prefix, err)
	}
	if prev, ok := seen[c.Name]; ok {
		return fmt.Errorf("%s.name %q duplicates instances[%d]", prefix, c.Name, prev)
	}
	seen[c.Name] = index
	if c.Uin <= 0 {
		return fmt.Errorf("%s.uin must be a positive QQ number", prefix)
	}
	if _, ok := validProfiles[c.App]; !ok {
		return fmt.Errorf("%s.app %q is not a supported gooq PC profile", prefix, c.App)
	}
	if c.SignURL == "" {
		return fmt.Errorf("%s.sign_url is required (gooq signing is fail-closed)", prefix)
	}
	u, err := url.Parse(c.SignURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s.sign_url must be a valid http(s) URL", prefix)
	}
	if _, ok := validFormats[c.SignFormat]; !ok {
		return fmt.Errorf("%s.sign_format must be gooq-v1, compat-v2, or legacy", prefix)
	}
	if c.SessionPath != "" {
		if strings.ContainsRune(c.SessionPath, '\x00') {
			return fmt.Errorf("%s.session_path contains NUL", prefix)
		}
		if !filepath.IsAbs(c.SessionPath) {
			clean := filepath.Clean(c.SessionPath)
			if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				return fmt.Errorf("%s.session_path must stay inside the deployment data directory", prefix)
			}
		}
	}
	if c.RenewalIntervalSeconds < 0 || c.RenewalJitterSeconds < 0 ||
		c.RenewalDrainTimeoutSeconds < 0 || c.RenewalTimeoutSeconds < 0 ||
		c.VerificationTimeoutSeconds < 0 || c.ReconnectIntervalSeconds < 0 ||
		c.ReconnectMaxIntervalSeconds < 0 {
		return fmt.Errorf("%s duration/interval fields must not be negative", prefix)
	}
	if strings.ContainsRune(c.MediaDir, '\x00') {
		return fmt.Errorf("%s.media_dir contains NUL", prefix)
	}
	if c.MaxMediaBytes < 0 || (c.MaxMediaBytes > 0 && c.MaxMediaBytes < 1024) || c.MaxMediaBytes > 100<<20 {
		return fmt.Errorf("%s.max_media_bytes must be between 1024 and %d", prefix, 100<<20)
	}
	return nil
}

func validateInstanceName(name string) error {
	if name == "." || name == ".." {
		return errors.New("must not be . or ..")
	}
	if strings.ContainsAny(name, `/\\:*?"<>|`) {
		return errors.New("must not contain path separators or reserved filename characters")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

// ---- adapter schema (mirrors core.AdapterSchema JSON) ----

type AdapterField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
}

type AdapterSchema struct {
	AdapterFields   []AdapterField `json:"adapter_fields,omitempty"`
	InstanceFields  []AdapterField `json:"instance_fields"`
	InstanceDefault map[string]any `json:"instance_default,omitempty"`
}

func adapterSchema() AdapterSchema {
	return AdapterSchema{
		InstanceDefault: map[string]any{
			"app":                        profileLinux39038,
			"sign_format":                formatGooqV1,
			"sign_token_env":             defaultSignTokenEnv,
			"preload":                    false,
			"session_renewal":            false,
			"reconnect":                  true,
			"reconnect_interval_seconds": 3,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "实例名称", Type: "text", Required: true,
				Placeholder: "qq-main", Description: "实例唯一名称；同时作为默认 session 目录 data/gooq/<name>/"},
			{Key: "uin", Label: "QQ 号", Type: "number", Required: true,
				Description: "登录的 QQ 号；复用 session 时需与 session 中的账号一致"},
			{Key: "app", Label: "PC Profile", Type: "select", Required: true,
				Options: []string{profileLinux39038, "linux-39038", profileLinux46494, profileLinux54395, "mac", "mac-52892", profileMac52194},
				Default: profileLinux39038, Description: "gooq PC 协议 profile，默认 linux=3.2.19-39038"},
			{Key: "session_path", Label: "Session 路径", Type: "text",
				Placeholder: "gooq/qq-main/session.json",
				Description: "留空使用 data/gooq/<name>/session.json；相对路径基于 data 目录，也可写绝对路径"},
			{Key: "device_name", Label: "设备名", Type: "text",
				Description: "首次登录创建 session 时使用；已有 session 会被忽略"},
			{Key: "sign_url", Label: "签名服务地址", Type: "text", Required: true,
				Placeholder: "http://127.0.0.1:8080",
				Description: "gooq signer HTTP 地址；未配置签名服务时登录失败（fail-closed）"},
			{Key: "sign_token", Label: "签名 Token", Type: "secret",
				Description: "签名服务 Bearer Token；留空时从 sign_token_file 或环境变量读取"},
			{Key: "sign_token_file", Label: "Token 文件", Type: "text",
				Description: "保存 Bearer Token 的文件路径；未填写 sign_token 时使用"},
			{Key: "sign_token_env", Label: "Token 环境变量", Type: "text", Default: defaultSignTokenEnv,
				Description: "未填写 token 或 token 文件时读取的环境变量名"},
			{Key: "sign_format", Label: "签名接口格式", Type: "select",
				Options: []string{formatGooqV1, formatCompatV2, formatLegacy}, Default: formatGooqV1,
				Description: "gooq-v1（默认）、compat-v2 或 legacy"},
			{Key: "preload", Label: "登录后预加载联系人", Type: "switch", Default: false},
			{Key: "session_renewal", Label: "会话自动续期", Type: "switch", Default: false,
				Description: "opt-in 凭证续期与异常设备验证"},
			{Key: "renewal_interval_seconds", Label: "续期间隔 (秒)", Type: "number",
				Description: "默认 7200；仅在开启会话自动续期时生效"},
			{Key: "renewal_jitter_seconds", Label: "续期随机抖动 (秒)", Type: "number",
				Description: "默认 600"},
			{Key: "renewal_drain_timeout_seconds", Label: "活跃请求排空超时 (秒)", Type: "number",
				Description: "默认 30"},
			{Key: "renewal_timeout_seconds", Label: "续期超时 (秒)", Type: "number",
				Description: "默认 90"},
			{Key: "verification_timeout_seconds", Label: "异常设备验证超时 (秒)", Type: "number",
				Description: "默认 180"},
			{Key: "reconnect", Label: "离线后重新登录", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 3},
			{Key: "reconnect_max_interval_seconds", Label: "Reconnect max interval (s)", Type: "number", Default: 30},
			{Key: "download_inbound_media", Label: "Download inbound media", Type: "switch", Default: false,
				Description: "Download inbound image/record/video/file media into attachment bytes (bounded by max_media_bytes)."},
			{Key: "media_dir", Label: "Inbound media directory (optional)", Type: "text",
				Description: "Save downloaded media files with 0600 permissions."},
			{Key: "max_media_bytes", Label: "Max media bytes", Type: "number", Default: 20 << 20},
		},
	}
}
