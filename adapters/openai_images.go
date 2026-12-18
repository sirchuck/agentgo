package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

type openAIImageAdapter struct{}

type openAIImageResponse struct {
	Data  []map[string]any `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (openAIImageAdapter) Execute(ctx context.Context, model ModelConfig, req Request) (Response, error) {
	prepared, err := prepareOpenAIModel(model)
	if err != nil {
		return Response{}, err
	}
	if strings.TrimSpace(prepared.ModelName) == "" && strings.TrimSpace(providerOptionString(prepared, "openai_default_image_model", "")) == "" {
		return Response{}, errors.New("OpenAI image requests require a model name")
	}
	if strings.TrimSpace(prepared.BaseURL) == "" {
		prepared.BaseURL = "https://api.openai.com"
	}
	prompt := openAIImagePrompt(req, prepared)
	if prompt == "" {
		return Response{}, errors.New("OpenAI image requests require a non-empty prompt")
	}
	images := collectMultipartMediaParts(req, "image")
	operation, err := openAIImageOperation(prepared, images)
	if err != nil {
		return Response{}, err
	}
	endpoint := openAIImageEndpoint(prepared, operation)
	var request *http.Request
	if operation == "edit" {
		body, contentType, err := buildOpenAIImageEditRequest(prepared, prompt, images)
		if err != nil {
			return Response{}, err
		}
		request, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
		if err != nil {
			return Response{}, err
		}
		request.Header.Set("Content-Type", contentType)
	} else {
		payload := buildOpenAIImageGenerationPayload(prepared, prompt)
		body, err := marshalProviderRequestJSON(payload)
		if err != nil {
			return Response{}, err
		}
		request, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return Response{}, err
		}
		request.Header.Set("Content-Type", "application/json")
	}
	applyModelHeaders(request, prepared)
	respBody, status, statusCode, headers, err := doAdapterRequestWithHeaders(request, modelTimeout(prepared, 10*time.Minute))
	if err != nil {
		return Response{}, err
	}
	if statusCode >= 300 {
		return Response{}, fmt.Errorf("OpenAI image endpoint returned %s: %s", status, strings.TrimSpace(string(respBody)))
	}
	response, err := parseOpenAIImageResponse(respBody, headers.Get("Content-Type"), prepared)
	if err != nil {
		return Response{}, err
	}
	response.Status = status
	response.StatusCode = statusCode
	if strings.TrimSpace(response.RawBody) == "" {
		response.RawBody = string(respBody)
	}
	return response, nil
}

func openAIImagePrompt(req Request, model ModelConfig) string {
	messagePrompt := strings.TrimSpace(flattenMessages(req.Messages))
	includeInstructions := providerOptionBool(model, "include_instructions_in_prompt", false)
	instructions := strings.TrimSpace(req.Instructions)
	switch {
	case messagePrompt != "" && includeInstructions && instructions != "":
		return strings.TrimSpace(instructions + "\n\n" + messagePrompt)
	case messagePrompt != "":
		return messagePrompt
	default:
		return instructions
	}
}

func openAIImageOperation(model ModelConfig, images []Part) (string, error) {
	operation := strings.ToLower(strings.TrimSpace(providerOptionString(model, "openai_image_operation", providerOptionString(model, "operation", "auto"))))
	hasImages := len(images) > 0
	switch operation {
	case "", "auto":
		if hasImages {
			return "edit", nil
		}
		return "generate", nil
	case "generate", "generation":
		if hasImages {
			return "", errors.New("OpenAI image generate mode does not accept source images; use auto/edit instead")
		}
		return "generate", nil
	case "edit", "edits":
		if !hasImages {
			return "", errors.New("OpenAI image edit mode requires at least one source image")
		}
		return "edit", nil
	default:
		return "", fmt.Errorf("unsupported OpenAI image operation: %s", operation)
	}
}

func openAIImageEndpoint(model ModelConfig, operation string) string {
	base := strings.TrimRight(strings.TrimSpace(model.BaseURL), "/")
	apiPath := strings.TrimSpace(model.APIPath)
	if strings.HasPrefix(apiPath, "http://") || strings.HasPrefix(apiPath, "https://") {
		return apiPath
	}
	defaultPath := "/v1/images/generations"
	if operation == "edit" {
		defaultPath = "/v1/images/edits"
	}
	if apiPath == "" {
		return base + defaultPath
	}
	lower := strings.ToLower(apiPath)
	if strings.Contains(lower, "/images/") {
		return base + defaultPath
	}
	if !strings.HasPrefix(apiPath, "/") {
		apiPath = "/" + apiPath
	}
	return base + apiPath
}

func buildOpenAIImageGenerationPayload(model ModelConfig, prompt string) map[string]any {
	payload := map[string]any{}
	for key, value := range providerOptionMap(model, "extra_body") {
		if strings.TrimSpace(key) == "" || value == nil {
			continue
		}
		payload[key] = value
	}
	modelName := strings.TrimSpace(model.ModelName)
	if modelName == "" {
		modelName = strings.TrimSpace(providerOptionString(model, "openai_default_image_model", ""))
	}
	payload[providerOptionString(model, "model_field", "model")] = modelName
	payload[providerOptionString(model, "prompt_field", "prompt")] = prompt
	delete(payload, "response_format") // GPT Image always returns base64; legacy response_format is unsupported.
	delete(payload, providerOptionString(model, "response_format_field", "response_format"))
	for _, key := range []string{"n", "size", "quality", "background", "output_format", "output_compression", "moderation", "user", "seed", "style"} {
		if value, ok := providerOptionValue(model, key); ok {
			payload[providerOptionString(model, key+"_field", key)] = value
		}
	}
	return payload
}

func buildOpenAIImageEditRequest(model ModelConfig, prompt string, images []Part) (*bytes.Buffer, string, error) {
	if len(images) == 0 {
		return nil, "", errors.New("OpenAI image edit mode requires at least one source image")
	}
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	modelName := strings.TrimSpace(model.ModelName)
	if modelName == "" {
		modelName = strings.TrimSpace(providerOptionString(model, "openai_default_image_model", ""))
	}
	_ = writer.WriteField(providerOptionString(model, "model_field", "model"), modelName)
	_ = writer.WriteField(providerOptionString(model, "prompt_field", "prompt"), prompt)
	for _, key := range []string{"n", "size", "quality", "background", "output_format", "output_compression", "input_fidelity", "moderation", "user", "seed", "style"} {
		if value, ok := providerOptionValue(model, key); ok && value != nil {
			_ = writer.WriteField(providerOptionString(model, key+"_field", key), fmt.Sprint(value))
		}
	}
	imageField := providerOptionString(model, "image_field", "image")
	multiImageField := providerOptionString(model, "images_field", imageField+"[]")
	if len(images) == 1 {
		part := images[0]
		field := imageField
		if strings.TrimSpace(providerOptionString(model, "single_image_field", "")) != "" {
			field = providerOptionString(model, "single_image_field", field)
		}
		if err := writeMultipartBinaryField(writer, field, part); err != nil {
			return nil, "", err
		}
	} else {
		for _, part := range images {
			if err := writeMultipartBinaryField(writer, multiImageField, part); err != nil {
				return nil, "", err
			}
		}
	}
	if mask := providerOptionString(model, "mask_data_url", ""); strings.TrimSpace(mask) != "" {
		_ = writer.WriteField(providerOptionString(model, "mask_field", "mask"), mask)
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return body, writer.FormDataContentType(), nil
}

func writeMultipartBinaryField(writer *multipart.Writer, field string, part Part) error {
	filename := strings.TrimSpace(part.Name)
	if filename == "" {
		filename = strings.TrimSpace(part.RelPath)
	}
	if filename == "" {
		filename = "image" + extensionForMIME(part.MIMEType)
	}
	payload, err := writer.CreateFormFile(field, filepath.Base(filename))
	if err != nil {
		return err
	}
	_, err = payload.Write(part.Data)
	return err
}

func parseOpenAIImageResponse(respBody []byte, contentType string, model ModelConfig) (Response, error) {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(contentType))
	if err == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(mediaType)), "multipart/") {
		return parseMultipartCapableResponse(respBody, contentType, model, func([]byte) (string, error) { return "", nil })
	}
	var parsed openAIImageResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return Response{}, fmt.Errorf("unable to parse OpenAI image response json: %w", err)
	}
	if parsed.Error != nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return Response{}, errors.New(strings.TrimSpace(parsed.Error.Message))
	}
	fileName := strings.TrimSpace(providerOptionString(model, "response_file_name", ""))
	mimeType := strings.TrimSpace(providerOptionString(model, "response_file_mime", openAIImageResultMIME(providerOptionString(model, "output_format", "png"))))
	extracted, err := resolveResponseMedia(respBody, model)
	if err != nil {
		return Response{}, err
	}
	if len(extracted.FileData) == 0 {
		return Response{}, errors.New("response contained no image output")
	}
	// The shared resolver has no format hint for a bare base64 payload.
	// Detect actual image bytes when possible, otherwise retain the configured format.
	actual := http.DetectContentType(extracted.FileData)
	if strings.HasPrefix(actual, "image/") {
		mimeType = actual
	} else if strings.HasPrefix(extracted.FileMIMEType, "image/") {
		mimeType = extracted.FileMIMEType
	}
	if fileName == "" {
		fileName = "openai_image"
	}
	extracted.FileName = defaultResponseFileName(fileName, mimeType, "openai_image")
	extracted.FileMIMEType = mimeType
	extracted.RawBody = string(respBody)
	return extracted, nil
}
