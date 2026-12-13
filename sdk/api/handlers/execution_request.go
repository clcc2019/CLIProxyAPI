package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/interfaces"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

type executionRequestMode struct {
	stream          bool
	allowImageModel bool
	forcedProvider  string
}

type preparedExecutionRequest struct {
	ctx                context.Context
	providers          []string
	normalizedModel    string
	request            coreexecutor.Request
	options            coreexecutor.Options
	passthroughHeaders bool
}

func (h *BaseAPIHandler) prepareExecutionRequest(ctx context.Context, handlerType, modelName string, rawJSON []byte, alt string, mode executionRequestMode) (preparedExecutionRequest, *interfaces.ErrorMessage) {
	if ctx == nil {
		ctx = context.Background()
	}

	forced := strings.ToLower(strings.TrimSpace(mode.forcedProvider))
	providers := []string(nil)
	normalizedModel := strings.TrimSpace(modelName)
	if forced != "" {
		// Forced-provider calls can use an internal auth-selection model that is
		// not exposed in the public model catalog (for example Interactions agents).
		providers = []string{forced}
	} else {
		var errMsg *interfaces.ErrorMessage
		providers, normalizedModel, errMsg = h.getRequestDetailsWithOptions(modelName, mode.allowImageModel)
		if errMsg != nil {
			return preparedExecutionRequest{}, errMsg
		}
		providers = adjustProvidersForEntryProtocol(handlerType, providers)
		if len(providers) == 0 {
			return preparedExecutionRequest{}, &interfaces.ErrorMessage{
				StatusCode: http.StatusServiceUnavailable,
				Error:      fmt.Errorf("no compatible provider is available for model %s on the %s protocol", normalizedModel, handlerType),
			}
		}
	}
	if !clientModelAllowedForContext(ctx, normalizedModel) {
		return preparedExecutionRequest{}, clientModelAccessError(normalizedModel)
	}

	metadata := requestExecutionMetadata(ctx)
	if metadata == nil {
		metadata = make(map[string]any, 4)
	}
	if boundFiles := clientAuthFilesFromContext(ctx); len(boundFiles) > 0 {
		boundIDs, missing := resolveClientAuthFileIDs(h.AuthManager, boundFiles)
		if len(missing) > 0 {
			return preparedExecutionRequest{}, &interfaces.ErrorMessage{
				StatusCode: http.StatusServiceUnavailable,
				Error: &coreauth.Error{
					Code:       "auth_binding_not_found",
					Message:    "configured auth file binding is not available",
					HTTPStatus: http.StatusServiceUnavailable,
				},
			}
		}
		if len(boundIDs) == 0 {
			return preparedExecutionRequest{}, &interfaces.ErrorMessage{
				StatusCode: http.StatusServiceUnavailable,
				Error: &coreauth.Error{
					Code:       "auth_binding_not_found",
					Message:    "configured auth file binding resolved to no credentials",
					HTTPStatus: http.StatusServiceUnavailable,
				},
			}
		}
		metadata[coreexecutor.AllowedAuthIDsMetadataKey] = boundIDs
	}
	if clientModelAliasDisabledFromContext(ctx) {
		metadata[coreexecutor.DisableModelAliasMetadataKey] = true
	}
	metadata[coreexecutor.RequestedModelMetadataKey] = modelName
	setReasoningEffortMetadata(metadata, handlerType, normalizedModel, rawJSON)
	passthroughHeaders := PassthroughHeadersEnabled(h.Cfg)
	if passthroughHeaders {
		metadata[coreexecutor.NeedResponseHeadersMetadataKey] = true
	}
	setServiceTierMetadata(metadata, rawJSON)
	requestMetadata := coreexecutor.RequestMetadata{
		Parsed:          true,
		RequestedModel:  modelName,
		NormalizedModel: normalizedModel,
		ReasoningEffort: metadataString(metadata, coreexecutor.ReasoningEffortMetadataKey),
		ServiceTier:     metadataString(metadata, coreexecutor.ServiceTierMetadataKey),
		RequestPath:     metadataString(metadata, coreexecutor.RequestPathMetadataKey),
		ContentType:     metadataString(metadata, coreexecutor.RequestContentTypeMetadataKey),
		IdempotencyKey:  metadataString(metadata, idempotencyKeyMetadataKey),
		Stream:          mode.stream,
	}
	requestMetadata.ExecutionSessionID = metadataString(metadata, coreexecutor.ExecutionSessionMetadataKey)
	parentSessionID := metadataString(metadata, coreexecutor.ParentSessionMetadataKey)
	if parentSessionID == "" {
		parentSessionID = extractParentSessionID(rawJSON)
	}
	ctx = coreusage.WithSessionHierarchy(ctx, requestMetadata.ExecutionSessionID, parentSessionID)

	payload := rawJSON
	if len(payload) == 0 {
		payload = nil
	}
	return preparedExecutionRequest{
		ctx:             ctx,
		providers:       providers,
		normalizedModel: normalizedModel,
		request: coreexecutor.Request{
			Model:   normalizedModel,
			Payload: payload,
		},
		options: coreexecutor.Options{
			Stream:          mode.stream,
			Alt:             alt,
			Headers:         requestHeadersFromContext(ctx),
			OriginalRequest: rawJSON,
			SourceFormat:    sdktranslator.FromString(handlerType),
			Metadata:        metadata,
			RequestMetadata: requestMetadata,
		},
		passthroughHeaders: passthroughHeaders,
	}, nil
}

func adjustProvidersForEntryProtocol(handlerType string, providers []string) []string {
	if len(providers) == 0 {
		return providers
	}
	handlerType = strings.ToLower(strings.TrimSpace(handlerType))
	if handlerType == "interactions" {
		for i, provider := range providers {
			if strings.EqualFold(strings.TrimSpace(provider), "gemini-interactions") {
				if i == 0 {
					return providers
				}
				out := make([]string, 0, len(providers))
				out = append(out, providers[i])
				out = append(out, providers[:i]...)
				out = append(out, providers[i+1:]...)
				return out
			}
		}
		return providers
	}
	switch handlerType {
	case "openai", "openai-response", "claude", "gemini":
		return providers
	}
	out := make([]string, 0, len(providers))
	for _, provider := range providers {
		if strings.EqualFold(strings.TrimSpace(provider), "gemini-interactions") {
			continue
		}
		out = append(out, provider)
	}
	return out
}

func extractParentSessionID(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	var find func(any) string
	find = func(v any) string {
		if arr, ok := v.([]any); ok {
			for _, child := range arr {
				if got := find(child); got != "" {
					return got
				}
			}
			return ""
		}
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		for _, key := range []string{"parent_session_id", "parentSessionId", "parent_session"} {
			if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		for _, key := range []string{"metadata", "client_metadata", "conversation", "input"} {
			if child, ok := m[key]; ok {
				if got := find(child); got != "" {
					return got
				}
			}
		}
		return ""
	}
	return find(value)
}

func metadataString(metadata map[string]any, key string) string {
	if len(metadata) == 0 {
		return ""
	}
	switch value := metadata[key].(type) {
	case string:
		return strings.TrimSpace(value)
	case []byte:
		return strings.TrimSpace(string(value))
	default:
		return ""
	}
}
