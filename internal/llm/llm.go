package llm

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type Tier int

const (
	Triage Tier = iota
	Review
)

// Client calls one configured provider.
type Client struct {
	Name     string
	provider Provider
	api      anthropic.Client
}

func NewClient(name string, p Provider) (*Client, error) {
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("provider %s: %w", name, err)
	}
	key := os.Getenv(p.APIKeyEnv)
	opts := []option.RequestOption{
		// Ignore ANTHROPIC_* variables: each provider is fully described by its config.
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(p.BaseURL),
		option.WithAPIKey(key),
	}
	if u, err := url.Parse(p.BaseURL); err == nil && u.Host != "api.anthropic.com" {
		// Compatible endpoints differ on which auth header they read; send both.
		opts = append(opts, option.WithAuthToken(key))
	}
	return &Client{Name: name, provider: p, api: anthropic.NewClient(opts...)}, nil
}

func (c *Client) model(t Tier) string {
	if t == Triage {
		return c.provider.TriageModel
	}
	return c.provider.ReviewModel
}

// Stream sends one plain message and streams the text of the reply to onDelta
// (which may be nil). It returns the full text.
func (c *Client) Stream(ctx context.Context, t Tier, system, user string, onDelta func(string)) (string, error) {
	if c.provider.Via == viaClaudeCode {
		return c.streamCLI(ctx, t, system, user, onDelta)
	}
	maxTokens := int64(16000)
	if t == Triage {
		maxTokens = 4000
	}
	stream := c.api.Messages.NewStreaming(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model(t)),
		MaxTokens: maxTokens,
		System:    []anthropic.TextBlockParam{{Text: system}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(user))},
	})
	var msg anthropic.Message
	var out strings.Builder
	for stream.Next() {
		ev := stream.Current()
		_ = msg.Accumulate(ev)
		if d, ok := ev.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if td, ok := d.Delta.AsAny().(anthropic.TextDelta); ok {
				out.WriteString(td.Text)
				if onDelta != nil {
					onDelta(td.Text)
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return out.String(), describe(c.Name, c.model(t), err)
	}
	switch msg.StopReason {
	case anthropic.StopReasonRefusal:
		return out.String(), fmt.Errorf("%s declined this request", c.model(t))
	case anthropic.StopReasonMaxTokens:
		note := "\n\n[reply cut off at the token limit]"
		if onDelta != nil {
			onDelta(note)
		}
		out.WriteString(note)
	}
	return out.String(), nil
}

// Ping sends the smallest useful request to a model, for duck doctor.
func (c *Client) Ping(ctx context.Context, t Tier) (time.Duration, error) {
	if c.provider.Via == viaClaudeCode {
		return c.pingCLI(ctx, t)
	}
	start := time.Now()
	_, err := c.api.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model(t)),
		MaxTokens: 16,
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("Reply with: ok"))},
	})
	if err != nil {
		return 0, describe(c.Name, c.model(t), err)
	}
	return time.Since(start), nil
}

// describe turns API errors into advice about which config field is wrong.
func describe(provider, model string, err error) error {
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("%s: cannot reach base_url: %w", provider, err)
		}
		return fmt.Errorf("%s: %w", provider, err)
	}
	switch apierr.StatusCode {
	case 401, 403:
		return fmt.Errorf("%s: key rejected (HTTP %d); check api_key_env", provider, apierr.StatusCode)
	case 404:
		return fmt.Errorf("%s: not found (HTTP 404); check base_url and the model name %q", provider, model)
	case 400:
		return fmt.Errorf("%s: request rejected (HTTP 400) for model %q: %s", provider, model, short(apierr.Error()))
	case 429:
		return fmt.Errorf("%s: rate limited or out of credit (HTTP 429)", provider)
	}
	return fmt.Errorf("%s: HTTP %d: %s", provider, apierr.StatusCode, short(apierr.Error()))
}

func short(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// Check is one result of Config.Check. Label and Model are empty when the
// provider's client could not be built.
type Check struct {
	Provider string
	Label    string // triage or review
	Model    string
	Took     time.Duration
	Err      error
}

// Check sends a tiny request to each configured model, reporting each result
// as it arrives. It returns whether the default provider works.
func (c *Config) Check(report func(Check)) bool {
	defaultOK := true
	for _, name := range c.ProviderNames() {
		p := c.Providers[name]
		client, err := NewClient(name, p)
		if err != nil {
			report(Check{Provider: name, Err: err})
			defaultOK = defaultOK && name != c.Default
			continue
		}
		for _, t := range []struct {
			label string
			tier  Tier
			model string
		}{{"triage", Triage, p.TriageModel}, {"review", Review, p.ReviewModel}} {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			took, err := client.Ping(ctx, t.tier)
			cancel()
			report(Check{Provider: name, Label: t.label, Model: t.model, Took: took, Err: err})
			defaultOK = defaultOK && (err == nil || name != c.Default)
		}
	}
	return defaultOK
}
