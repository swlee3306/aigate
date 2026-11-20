package broker

import (
	"bytes"
	"encoding/json"
	"errors"
)

// ChatConfig is the optional `chat` block of broker.json (docs/62):
//
//	"chat": {"enabled": false, "per_hour": 60, "model": "...", "pricing": {...}, "max_output_tokens": 1200}
//
// Absent block or absent keys take the defaults. enabled is a tri-state: an
// explicit false is a HARD OFF that the console switch cannot override;
// explicit true or absent leave the decision to the runtime switch
// (chat-switch.json, absent = off; see chat_switch.go). An explicit 0 or negative limit is refused, like every
// other limit. model overrides openai.model for the chat only; like
// review_model it needs its own price (pricing) when it differs from
// openai.model, and pricing without such a model is refused.
type ChatConfig struct {
	Enabled         *bool    `json:"enabled,omitempty"`
	PerHour         int      `json:"per_hour"`
	Model           string   `json:"model,omitempty"`
	Pricing         *Pricing `json:"pricing,omitempty"`
	MaxOutputTokens int64    `json:"max_output_tokens"`
}

const (
	defaultChatPerHour         = 60
	defaultChatMaxOutputTokens = 1200
)

var errBadChat = errors.New("chat 설정이 올바르지 않습니다(model이 openai.model과 다르면 chat.pricing이 필요하고, 한도는 생략하거나 양수여야 합니다)")

func defaultChat() ChatConfig {
	return ChatConfig{PerHour: defaultChatPerHour, MaxOutputTokens: defaultChatMaxOutputTokens}
}

// UnmarshalJSON is presence-aware and strict (unknown keys refused).
func (c *ChatConfig) UnmarshalJSON(b []byte) error {
	var a struct {
		Enabled         *bool    `json:"enabled"`
		PerHour         *int     `json:"per_hour"`
		Model           *string  `json:"model"`
		Pricing         *Pricing `json:"pricing"`
		MaxOutputTokens *int64   `json:"max_output_tokens"`
	}
	if err := strictDecode(b, &a); err != nil {
		return errConfigFormat
	}
	// an explicit null is ambiguous (it would read as "absent"): refuse it
	var keys map[string]json.RawMessage
	if json.Unmarshal(b, &keys) != nil || bytes.Equal(bytes.TrimSpace(keys["enabled"]), []byte("null")) && keys["enabled"] != nil {
		return errConfigFormat
	}
	*c = defaultChat()
	if a.Enabled != nil {
		v := *a.Enabled
		c.Enabled = &v
	}
	if a.PerHour != nil {
		if *a.PerHour <= 0 {
			return errBadLimit
		}
		c.PerHour = *a.PerHour
	}
	if a.MaxOutputTokens != nil {
		if *a.MaxOutputTokens <= 0 {
			return errBadLimit
		}
		c.MaxOutputTokens = *a.MaxOutputTokens
	}
	if a.Model != nil {
		if *a.Model == "" {
			return errBadChat // present but empty: a typo, not "use openai.model"
		}
		c.Model = *a.Model
	}
	c.Pricing = a.Pricing
	return nil
}

func (c ChatConfig) validate(oa OpenAIConfig) error {
	if c.Model != "" && c.Model != oa.Model {
		if c.Pricing == nil || !goodPositive(c.Pricing.InputPerMTok) || !goodPositive(c.Pricing.OutputPerMTok) {
			return errBadChat
		}
	} else if c.Pricing != nil {
		return errBadChat
	}
	if c.PerHour <= 0 || c.MaxOutputTokens <= 0 {
		return errBadLimit
	}
	return nil
}

// ModelAndPricing is the model the chat calls and the price its budget is
// reserved and settled with.
func (c ChatConfig) ModelAndPricing(oa OpenAIConfig) (string, Pricing) {
	if c.Model == "" || c.Model == oa.Model {
		return oa.Model, oa.Pricing
	}
	return c.Model, *c.Pricing
}

// HardOff reports an explicit `"enabled": false` in broker.json.
func (c ChatConfig) HardOff() bool { return c.Enabled != nil && !*c.Enabled }
