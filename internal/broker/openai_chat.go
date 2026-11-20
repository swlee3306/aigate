package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Responses API with function tools (docs/62 chat). Verified against the
// official function-calling guide at implementation time: tools are
// {type:function,name,description,parameters,strict}; the model answers with
// output items of type function_call {id,call_id,name,arguments(JSON string)};
// the next request carries the earlier items again plus a function_call_output
// {call_id,output} per call; with store:false (no server-side state) a
// reasoning model's reasoning items must be sent back too, which needs
// include:["reasoning.encrypted_content"]. No part of this was exercised
// against the real service (see the task report).

// errChatNoTools means the model (or the account) cannot do tool calls; the
// handler maps it to the fixed code model_no_tools.
var errChatNoTools = errors.New("model has no tool support")

// ChatCall is one function call the model asked for (not yet validated).
type ChatCall struct {
	ItemID    string // the output item's id (fc_...), may be empty
	CallID    string // the id the result must name
	Name      string
	Arguments string // the JSON text the model wrote
}

// ChatReasoning is one opaque reasoning item (encrypted_content) the next
// request must carry back.
type ChatReasoning struct {
	ID        string
	Encrypted string
}

// ChatOutput is what one model call produced.
type ChatOutput struct {
	Text      string // the final answer; "" when only calls came
	Calls     []ChatCall
	Reasoning []ChatReasoning
}

type openAIChatResponse struct {
	Status string `json:"status"`
	Output []struct {
		Type             string `json:"type"`
		ID               string `json:"id"`
		CallID           string `json:"call_id"`
		Name             string `json:"name"`
		Arguments        string `json:"arguments"`
		EncryptedContent string `json:"encrypted_content"`
		Content          []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Usage *openAIUsage `json:"usage"`
}

// classifyNoTools decides from a bounded error body whether the API refused
// because tool calls are not supported. The body text is only matched here:
// it is never returned, logged or stored.
func classifyNoTools(status int, body []byte) bool {
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return false
	}
	p := strings.ToLower(e.Error.Param)
	if p == "tools" || strings.HasPrefix(p, "tools.") || strings.HasPrefix(p, "tools[") || p == "tool_choice" {
		return true
	}
	m := strings.ToLower(e.Error.Message)
	return strings.Contains(m, "tool") && (strings.Contains(m, "not support") || strings.Contains(m, "unsupported"))
}

// ChatTurn sends one hop: the instructions, the full item history, the fixed
// tool list. tools and input are built by the caller from validated data only.
// Every failure is errUpstream or errChatNoTools; the usage is returned
// whenever the response reported it.
func (c *OpenAIClient) ChatTurn(ctx context.Context, key, model, system string, input, tools []any, noTools bool, maxTokens int64) (ChatOutput, Usage, error) {
	base := c.BaseURL
	if base == "" {
		base = DefaultOpenAIBaseURL
	}
	choice := "auto"
	if noTools {
		choice = "none"
	}
	body, err := json.Marshal(map[string]any{
		"model":             model,
		"instructions":      system,
		"input":             input,
		"tools":             tools,
		"tool_choice":       choice,
		"max_output_tokens": maxTokens,
		"store":             false,
		"include":           []string{"reasoning.encrypted_content"},
	})
	if err != nil {
		return ChatOutput{}, Usage{}, errUpstream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v1/responses", bytes.NewReader(body))
	if err != nil {
		return ChatOutput{}, Usage{}, errUpstream
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", openAIUserAgent)
	hc := c.HTTP
	if hc == nil {
		hc = newOpenAIHTTP()
	}
	resp, err := hc.Do(req)
	if err != nil {
		return ChatOutput{}, Usage{}, errUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		eb, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if classifyNoTools(resp.StatusCode, eb) {
			return ChatOutput{}, Usage{}, errChatNoTools
		}
		return ChatOutput{}, Usage{}, errUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenAIResponse+1))
	if err != nil || len(raw) > maxOpenAIResponse {
		return ChatOutput{}, Usage{}, errUpstream
	}
	var out openAIChatResponse
	if json.Unmarshal(raw, &out) != nil {
		return ChatOutput{}, Usage{}, errUpstream
	}
	var u Usage
	if out.Usage != nil {
		u = Usage{InputTokens: out.Usage.InputTokens, OutputTokens: out.Usage.OutputTokens}
	}
	if out.Status != "completed" {
		return ChatOutput{}, u, errUpstream
	}
	var res ChatOutput
	for _, item := range out.Output {
		switch item.Type {
		case "message":
			for _, p := range item.Content {
				if p.Type != "output_text" { // refusal or anything unknown
					return ChatOutput{}, u, errUpstream
				}
				res.Text += p.Text
			}
		case "function_call":
			res.Calls = append(res.Calls, ChatCall{ItemID: item.ID, CallID: item.CallID, Name: item.Name, Arguments: item.Arguments})
		case "reasoning":
			res.Reasoning = append(res.Reasoning, ChatReasoning{ID: item.ID, Encrypted: item.EncryptedContent})
		default:
			// unknown item kinds are ignored: they are never echoed back
		}
	}
	if len(res.Calls) == 0 && res.Text == "" {
		return ChatOutput{}, u, errUpstream
	}
	return res, u, nil
}
