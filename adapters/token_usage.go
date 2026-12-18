package adapters

import (
	"encoding/json"
	"math"
)

// extractReportedTokenUsage recognizes the token-usage fields returned by the
// text providers AgentGO supports. Unknown/custom providers simply return no
// reported counts and AgentGO can use its bounded local estimate instead.
func extractReportedTokenUsage(body []byte) TokenUsage {
	// Decode only accounting fields. Image/audio response payloads can be large;
	// usage observation must not allocate another copy of their content strings.
	var root struct {
		Usage           map[string]any `json:"usage"`
		UsageMetadata   map[string]any `json:"usageMetadata"`
		PromptEvalCount any            `json:"prompt_eval_count"`
		EvalCount       any            `json:"eval_count"`
	}
	if len(body) == 0 || json.Unmarshal(body, &root) != nil {
		return TokenUsage{}
	}

	// Gemini generateContent usage metadata. totalTokenCount includes thinking
	// tokens, so use total minus prompt when both are available.
	if usage := root.UsageMetadata; usage != nil {
		input, inputOK := nonNegativeJSONInt(usage["promptTokenCount"])
		total, totalOK := nonNegativeJSONInt(usage["totalTokenCount"])
		output, outputOK := 0, false
		if totalOK && inputOK && total >= input {
			output, outputOK = total-input, true
		} else {
			candidates, candidatesOK := nonNegativeJSONInt(usage["candidatesTokenCount"])
			thoughts, thoughtsOK := nonNegativeJSONInt(usage["thoughtsTokenCount"])
			if candidatesOK || thoughtsOK {
				output, outputOK = candidates+thoughts, true
			}
		}
		return TokenUsage{InputTokens: input, OutputTokens: output, InputReported: inputOK, OutputReported: outputOK}
	}

	// Ollama generate/chat response counts.
	input, inputOK := nonNegativeJSONInt(root.PromptEvalCount)
	output, outputOK := nonNegativeJSONInt(root.EvalCount)
	if inputOK || outputOK {
		return TokenUsage{InputTokens: input, OutputTokens: output, InputReported: inputOK, OutputReported: outputOK}
	}

	usage := root.Usage
	if usage == nil {
		return TokenUsage{}
	}

	// OpenAI Responses and Anthropic Messages both use input_tokens and
	// output_tokens. Anthropic cache counts are separate and are included in the
	// task total because they still represent provider-processed input tokens.
	input, inputOK = nonNegativeJSONInt(usage["input_tokens"])
	output, outputOK = nonNegativeJSONInt(usage["output_tokens"])
	if inputOK || outputOK {
		if cached, ok := nonNegativeJSONInt(usage["cache_creation_input_tokens"]); ok && inputOK {
			input += cached
		}
		if cached, ok := nonNegativeJSONInt(usage["cache_read_input_tokens"]); ok && inputOK {
			input += cached
		}
		return TokenUsage{InputTokens: input, OutputTokens: output, InputReported: inputOK, OutputReported: outputOK}
	}

	// OpenAI-compatible Chat Completions shape.
	input, inputOK = nonNegativeJSONInt(usage["prompt_tokens"])
	output, outputOK = nonNegativeJSONInt(usage["completion_tokens"])
	return TokenUsage{InputTokens: input, OutputTokens: output, InputReported: inputOK, OutputReported: outputOK}
}

func nonNegativeJSONInt(value any) (int, bool) {
	var number int64
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 || math.Trunc(typed) != typed || typed > float64(math.MaxInt) {
			return 0, false
		}
		number = int64(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil || parsed < 0 {
			return 0, false
		}
		number = parsed
	case int:
		if typed < 0 {
			return 0, false
		}
		return typed, true
	case int64:
		if typed < 0 || typed > int64(math.MaxInt) {
			return 0, false
		}
		number = typed
	default:
		return 0, false
	}
	if number > int64(math.MaxInt) {
		return 0, false
	}
	return int(number), true
}
