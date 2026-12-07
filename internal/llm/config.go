// Package llm holds provider configuration and the calls duckcode makes to
// models. Every provider speaks the Anthropic Messages API, so one SDK client
// with a configurable base URL serves all of them.
package llm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"

	"github.com/BurntSushi/toml"
)

type Provider struct {
	BaseURL     string `toml:"base_url"`
	APIKeyEnv   string `toml:"api_key_env"`
	TriageModel string `toml:"triage_model"`
	ReviewModel string `toml:"review_model"`
	// Via is "" for the Messages API at BaseURL, or "claude-code" to run
	// replies through the installed Claude Code CLI (subscription login).
	Via string `toml:"via"`
}

type Config struct {
	Default   string              `toml:"default"`
	Mode      string              `toml:"mode"`   // learn, balanced, ship
	Voice     string              `toml:"voice"`  // mentor, peer
	Volume    string              `toml:"volume"` // quiet, normal, chatty
	Providers map[string]Provider `toml:"providers"`
}

// presets fill in whatever a known provider's config leaves out. MiMo has no
// default base URL or models: the base URL is shown on each user's Token Plan
// page, and the model names are an open question in the design doc.
var presets = map[string]Provider{
	"claude": {
		BaseURL:     "https://api.anthropic.com",
		APIKeyEnv:   "ANTHROPIC_API_KEY",
		TriageModel: "claude-haiku-5-5",
		ReviewModel: "claude-sonnet-5-5",
	},
	"claude-code": {
		Via:         viaClaudeCode,
		TriageModel: "haiku",
		ReviewModel: "sonnet",
	},
	"deepseek": {
		BaseURL:     "https://api.deepseek.com/anthropic",
		APIKeyEnv:   "DEEPSEEK_API_KEY",
		TriageModel: "deepseek-flash",
		ReviewModel: "deepseek-v4-pro",
	},
	"mimo": {
		APIKeyEnv: "MIMO_API_KEY",
	},
}

// presetOrder decides which provider is the default when the config names none.
var presetOrder = []string{"claude", "claude-code", "deepseek", "mimo"}

func ConfigPath() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "duck", "config.toml")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "duck", "config.toml")
}

// LoadConfig reads the config file, if any, and fills in presets and defaults.
func LoadConfig() (*Config, error) {
	cfg := &Config{}
	if _, err := toml.DecodeFile(ConfigPath(), cfg); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("reading %s: %w", ConfigPath(), err)
	}
	if cfg.Providers == nil {
		cfg.Providers = map[string]Provider{}
	}
	for name, preset := range presets {
		p, ok := cfg.Providers[name]
		if !ok {
			// Unconfigured presets are only offered when their key is present,
			// or, for the CLI route, when the CLI is installed.
			if !presetAvailable(preset) {
				continue
			}
		}
		if p.BaseURL == "" {
			p.BaseURL = preset.BaseURL
		}
		if p.APIKeyEnv == "" {
			p.APIKeyEnv = preset.APIKeyEnv
		}
		if p.TriageModel == "" {
			p.TriageModel = preset.TriageModel
		}
		if p.ReviewModel == "" {
			p.ReviewModel = preset.ReviewModel
		}
		cfg.Providers[name] = p
	}
	if cfg.Default == "" {
		for _, name := range presetOrder {
			if _, ok := cfg.Providers[name]; ok {
				cfg.Default = name
				break
			}
		}
	}
	if cfg.Default == "" && len(cfg.Providers) > 0 {
		cfg.Default = cfg.ProviderNames()[0]
	}
	cfg.Mode = oneOf(cfg.Mode, "balanced", "learn", "ship")
	cfg.Voice = oneOf(cfg.Voice, "peer", "mentor")
	cfg.Volume = oneOf(cfg.Volume, "normal", "quiet", "chatty")
	return cfg, nil
}

func presetAvailable(p Provider) bool {
	if p.Via == viaClaudeCode {
		_, err := exec.LookPath("claude")
		return err == nil
	}
	return os.Getenv(p.APIKeyEnv) != ""
}

func oneOf(v, def string, others ...string) string {
	for _, o := range others {
		if v == o {
			return v
		}
	}
	return def
}

func (c *Config) ProviderNames() []string {
	names := make([]string, 0, len(c.Providers))
	for n := range c.Providers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Validate reports what is missing for a provider before any request is made.
func (p Provider) Validate() error {
	if p.Via == viaClaudeCode {
		if p.TriageModel == "" || p.ReviewModel == "" {
			return errors.New("triage_model and review_model must both be set")
		}
		if _, err := exec.LookPath("claude"); err != nil {
			return errNoCLI
		}
		return nil
	}
	switch {
	case p.BaseURL == "":
		return errors.New("base_url is not set")
	case p.APIKeyEnv == "":
		return errors.New("api_key_env is not set")
	case os.Getenv(p.APIKeyEnv) == "":
		return fmt.Errorf("environment variable %s is empty", p.APIKeyEnv)
	case p.TriageModel == "" || p.ReviewModel == "":
		return errors.New("triage_model and review_model must both be set")
	}
	return nil
}

// SaveUserPrefs writes mode and voice into the config file, keeping the rest.
func SaveUserPrefs(mode, voice string) error {
	return SaveSettings(map[string]string{"mode": mode, "voice": voice})
}

// SaveSettings writes top-level keys (default, mode, voice, volume) into the
// config file, keeping the rest.
func SaveSettings(kv map[string]string) error {
	path := ConfigPath()
	raw := map[string]any{}
	if _, err := toml.DecodeFile(path, &raw); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for k, v := range kv {
		raw[k] = v
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return toml.NewEncoder(f).Encode(raw)
}
