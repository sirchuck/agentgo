package adapters

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"time"
)

// ResponseMetadata is safe for client display/persistence. Never copy the raw
// provider body, headers, request, content, tool arguments, or arbitrary strings.
// All durations here are seconds. Provider fields retain their original units.
type ResponseMetadata struct {
	Provider                  string         `json:"provider,omitempty"`
	Model                     string         `json:"model,omitempty"`
	RequestSeconds            float64        `json:"requestSeconds"`
	InputTokens               *int           `json:"inputTokens,omitempty"`
	OutputTokens              *int           `json:"outputTokens,omitempty"`
	GenerationTokensPerSecond *float64       `json:"generationTokensPerSecond,omitempty"`
	PromptTokensPerSecond     *float64       `json:"promptTokensPerSecond,omitempty"`
	EffectiveTokensPerSecond  *float64       `json:"effectiveTokensPerSecond,omitempty"`
	EstimatedCostUSD          *float64       `json:"estimatedCostUSD,omitempty"`
	ProviderFields            map[string]any `json:"providerFields,omitempty"`
}

var metadataIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\-]{0,159}$`)
var metadataEnum = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_\-]{0,63}$`)

// Keep known statistical fields only, including known nested token-detail
// structures. Unknown/custom fields are deliberately not exposed by default.
var metadataUsageNumbers = map[string]bool{
	"input_tokens": true, "output_tokens": true, "total_tokens": true, "prompt_tokens": true, "completion_tokens": true,
	"cached_tokens": true, "reasoning_tokens": true, "audio_tokens": true, "text_tokens": true, "image_tokens": true,
	"accepted_prediction_tokens": true, "rejected_prediction_tokens": true, "cache_creation_input_tokens": true, "cache_read_input_tokens": true,
	"ephemeral_5m_input_tokens": true, "ephemeral_1h_input_tokens": true, "promptTokenCount": true, "candidatesTokenCount": true,
	"totalTokenCount": true, "cachedContentTokenCount": true, "thoughtsTokenCount": true, "toolUsePromptTokenCount": true, "tokenCount": true,
	"inputTokens": true, "outputTokens": true, "totalTokens": true, "web_search_requests": true, "web_fetch_requests": true,
}
var metadataUsageObjects = map[string]bool{"input_tokens_details": true, "output_tokens_details": true, "prompt_tokens_details": true, "completion_tokens_details": true, "cache_creation": true, "server_tool_use": true}
var metadataUsageArrays = map[string]bool{"promptTokensDetails": true, "cacheTokensDetails": true, "candidatesTokensDetails": true, "toolUsePromptTokensDetails": true}

func safeMetadataNumber(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok && n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0)
}
func safeMetadataEnum(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && metadataEnum.MatchString(s)
}
func metadataUsage(v any, depth int) map[string]any {
	in, ok := v.(map[string]any)
	if !ok || depth > 4 {
		return nil
	}
	out := map[string]any{}
	for k, v := range in {
		switch {
		case metadataUsageNumbers[k]:
			if n, ok := safeMetadataNumber(v); ok {
				out[k] = n
			}
		case metadataUsageObjects[k]:
			if child := metadataUsage(v, depth+1); len(child) > 0 {
				out[k] = child
			}
		case metadataUsageArrays[k]:
			if arr, ok := v.([]any); ok {
				safe := []any{}
				for i, item := range arr {
					if i >= 16 {
						break
					}
					if child := metadataUsage(item, depth+1); len(child) > 0 {
						safe = append(safe, child)
					}
				}
				if len(safe) > 0 {
					out[k] = safe
				}
			}
		case k == "modality":
			if s, ok := safeMetadataEnum(v); ok {
				out[k] = s
			}
		}
	}
	return out
}
func metadataSafety(v any) []any {
	arr, _ := v.([]any)
	out := []any{}
	for i, item := range arr {
		if i >= 16 {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		s := map[string]any{}
		for _, k := range []string{"category", "probability", "severity"} {
			if x, ok := safeMetadataEnum(m[k]); ok {
				s[k] = x
			}
		}
		for _, k := range []string{"probabilityScore", "severityScore"} {
			if x, ok := safeMetadataNumber(m[k]); ok {
				s[k] = x
			}
		}
		if b, ok := m["blocked"].(bool); ok {
			s["blocked"] = b
		}
		if len(s) > 0 {
			out = append(out, s)
		}
	}
	return out
}
func collectResponseMetadata(model ModelConfig, resp Response, elapsed time.Duration) *ResponseMetadata {
	m := &ResponseMetadata{RequestSeconds: elapsed.Seconds(), ProviderFields: map[string]any{}}
	if metadataIdentifier.MatchString(model.Provider) {
		m.Provider = model.Provider
	} else if metadataIdentifier.MatchString(model.Adapter) {
		m.Provider = model.Adapter
	}
	if metadataIdentifier.MatchString(model.ModelName) {
		m.Model = model.ModelName
	}
	if resp.TokenUsage.InputReported {
		n := resp.TokenUsage.InputTokens
		m.InputTokens = &n
	}
	if resp.TokenUsage.OutputReported {
		n := resp.TokenUsage.OutputTokens
		m.OutputTokens = &n
		if elapsed > 0 {
			rate := float64(n) / elapsed.Seconds()
			m.EffectiveTokensPerSecond = &rate
		}
	}
	var root map[string]any
	if json.Unmarshal([]byte(resp.RawBody), &root) == nil {
		for _, k := range []string{"model", "modelVersion"} {
			if s, ok := root[k].(string); ok && metadataIdentifier.MatchString(s) {
				m.ProviderFields[k] = s
				m.Model = s
			}
		}
		for _, k := range []string{"status", "done_reason", "stop_reason", "finish_reason", "service_tier", "object", "type"} {
			if s, ok := safeMetadataEnum(root[k]); ok {
				m.ProviderFields[k] = s
			}
		}
		if b, ok := root["done"].(bool); ok {
			m.ProviderFields["done"] = b
		}
		for _, k := range []string{"total_duration", "load_duration", "prompt_eval_duration", "eval_duration", "prompt_eval_count", "eval_count"} {
			if n, ok := safeMetadataNumber(root[k]); ok {
				m.ProviderFields[k] = n
			}
		}
		for _, k := range []string{"usage", "usageMetadata"} {
			if u := metadataUsage(root[k], 0); len(u) > 0 {
				m.ProviderFields[k] = u
			}
		}
		if reason, ok := root["incomplete_details"].(map[string]any); ok {
			if s, ok := safeMetadataEnum(reason["reason"]); ok {
				m.ProviderFields["incomplete_reason"] = s
			}
		}
		// Chat Completions and Gemini put finish reasons/safety in choices/candidates.
		for _, k := range []string{"choices", "candidates"} {
			if a, ok := root[k].([]any); ok {
				out := []any{}
				for i, item := range a {
					if i >= 16 {
						break
					}
					c, ok := item.(map[string]any)
					if !ok {
						continue
					}
					safe := map[string]any{}
					for _, f := range []string{"finish_reason", "finishReason"} {
						if s, ok := safeMetadataEnum(c[f]); ok {
							safe[f] = s
						}
					}
					if ratings := metadataSafety(c["safetyRatings"]); len(ratings) > 0 {
						safe["safetyRatings"] = ratings
					}
					if len(safe) > 0 {
						out = append(out, safe)
					}
				}
				if len(out) > 0 {
					m.ProviderFields[k] = out
				}
			}
		}
		if f, ok := root["promptFeedback"].(map[string]any); ok {
			safe := map[string]any{}
			if s, ok := safeMetadataEnum(f["blockReason"]); ok {
				safe["blockReason"] = s
			}
			if a := metadataSafety(f["safetyRatings"]); len(a) > 0 {
				safe["safetyRatings"] = a
			}
			if len(safe) > 0 {
				m.ProviderFields["promptFeedback"] = safe
			}
		}
		for _, pair := range []struct {
			count, duration string
			dest            **float64
		}{{"eval_count", "eval_duration", &m.GenerationTokensPerSecond}, {"prompt_eval_count", "prompt_eval_duration", &m.PromptTokensPerSecond}} {
			n, nOK := safeMetadataNumber(root[pair.count])
			d, dOK := safeMetadataNumber(root[pair.duration])
			if nOK && dOK && d > 0 {
				rate := n * 1e9 / d
				if !math.IsInf(rate, 0) && !math.IsNaN(rate) {
					*pair.dest = &rate
				}
			}
		}
	}
	// Do not expose any API credentials even if an endpoint echoes them in an
	// otherwise allowed metadata field. Numeric statistics are unaffected.
	secrets := []string{model.APIKey, resolveConfiguredAPIKey(model), model.APIPass, model.APIUser}
	for _, value := range model.Headers {
		secrets = append(secrets, value)
	}
	var scrub func(any) any
	scrub = func(v any) any {
		switch x := v.(type) {
		case string:
			for _, s := range secrets {
				if s = strings.TrimSpace(s); s != "" && strings.Contains(x, s) {
					return nil
				}
			}
			return x
		case map[string]any:
			for k, value := range x {
				if clean := scrub(value); clean != nil {
					x[k] = clean
				} else {
					delete(x, k)
				}
			}
			return x
		case []any:
			for i, value := range x {
				x[i] = scrub(value)
			}
			return x
		default:
			return v
		}
	}
	if s := scrub(m.Model); s == nil {
		m.Model = ""
	}
	if s := scrub(m.Provider); s == nil {
		m.Provider = ""
	}
	scrub(m.ProviderFields)
	return m
}
