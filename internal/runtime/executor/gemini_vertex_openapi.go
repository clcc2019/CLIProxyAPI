package executor

import (
	"context"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

func normalizeVertexOpenAPIRequest(req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Request, cliproxyexecutor.Options) {
	normalizedModel := helps.NormalizeVertexOpenAPIModel(req.Model)
	if normalizedModel == "" || normalizedModel == req.Model {
		return req, opts
	}
	if len(opts.OriginalRequest) == 0 && len(req.Payload) > 0 {
		opts.OriginalRequest = req.Payload
	}
	req.Model = normalizedModel
	return req, opts
}

func hasVertexServiceAccount(auth *cliproxyauth.Auth) bool {
	if auth == nil || auth.Metadata == nil {
		return false
	}
	serviceAccount, ok := auth.Metadata["service_account"].(map[string]any)
	return ok && len(serviceAccount) > 0
}

func (e *GeminiVertexExecutor) vertexOpenAPILocation(auth *cliproxyauth.Auth, defaultLocation string) string {
	if explicit := helps.VertexExplicitOpenAPILocation(e.cfg, auth); explicit != "" {
		return explicit
	}
	return helps.VertexOpenAPILocation(auth, defaultLocation)
}

func (e *GeminiVertexExecutor) resolveOpenAPICredentials(ctx context.Context, auth *cliproxyauth.Auth) (baseURL, credential string, err error) {
	apiKey, configuredBaseURL := vertexAPICreds(auth)
	baseURL = configuredBaseURL
	if apiKey == "" || hasVertexServiceAccount(auth) {
		projectID, location, serviceAccount, errCreds := vertexCreds(auth)
		if errCreds != nil {
			return "", "", errCreds
		}
		token, errToken := vertexAccessToken(ctx, e.cfg, auth, serviceAccount)
		if errToken != nil {
			return "", "", statusErr{code: http.StatusInternalServerError, msg: "internal server error"}
		}
		if strings.TrimSpace(token) == "" {
			return "", "", statusErr{code: http.StatusUnauthorized, msg: "missing access token"}
		}
		authBaseURL := helps.VertexAuthBaseURL(auth)
		openAPILocation := e.vertexOpenAPILocation(auth, location)
		if strings.Contains(authBaseURL, "/locations/") {
			openAPILocation = helps.VertexExplicitOpenAPILocation(e.cfg, auth)
		}
		return helps.VertexServiceAccountOpenAPIBaseURL(authBaseURL, vertexAPIVersion, projectID, openAPILocation), token, nil
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://aiplatform.googleapis.com"
	}
	if helps.IsGoogleVertexHost(baseURL) {
		return "", "", statusErr{code: http.StatusBadRequest, msg: "vertex endpoints/openapi on aiplatform.googleapis.com requires service account credentials"}
	}
	openAPILocation := helps.VertexExplicitOpenAPILocation(e.cfg, auth)
	if !strings.Contains(baseURL, "/locations/") && openAPILocation == "" {
		openAPILocation = e.vertexOpenAPILocation(auth, "")
	}
	return helps.VertexAPIKeyOpenAPIBaseURL(baseURL, vertexAPIVersion, helps.VertexAuthProjectID(auth), openAPILocation), apiKey, nil
}

func vertexOpenAPIAuth(auth *cliproxyauth.Auth, baseURL, credential string) *cliproxyauth.Auth {
	if auth == nil {
		return &cliproxyauth.Auth{Attributes: map[string]string{"base_url": baseURL, "api_key": credential}}
	}
	clone := auth.Clone()
	if clone.Attributes == nil {
		clone.Attributes = make(map[string]string)
	}
	clone.Attributes["base_url"] = baseURL
	clone.Attributes["api_key"] = credential
	return clone
}

func (e *GeminiVertexExecutor) executeOpenAPI(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	req, opts = normalizeVertexOpenAPIRequest(req, opts)
	baseURL, credential, err := e.resolveOpenAPICredentials(ctx, auth)
	if err != nil {
		return cliproxyexecutor.Response{}, err
	}
	return NewOpenAICompatExecutor(e.Identifier(), e.cfg).Execute(ctx, vertexOpenAPIAuth(auth, baseURL, credential), req, opts)
}

func (e *GeminiVertexExecutor) executeOpenAPIStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	req, opts = normalizeVertexOpenAPIRequest(req, opts)
	baseURL, credential, err := e.resolveOpenAPICredentials(ctx, auth)
	if err != nil {
		return nil, err
	}
	return NewOpenAICompatExecutor(e.Identifier(), e.cfg).ExecuteStream(ctx, vertexOpenAPIAuth(auth, baseURL, credential), req, opts)
}

func (e *GeminiVertexExecutor) countOpenAPITokens(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	req, opts = normalizeVertexOpenAPIRequest(req, opts)
	baseURL, credential, err := e.resolveOpenAPICredentials(ctx, auth)
	if err != nil {
		return cliproxyexecutor.Response{}, err
	}
	return NewOpenAICompatExecutor(e.Identifier(), e.cfg).CountTokens(ctx, vertexOpenAPIAuth(auth, baseURL, credential), req, opts)
}
