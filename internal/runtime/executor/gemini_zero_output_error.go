package executor

import (
	"net/http"

	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

func newGeminiZeroOutputError(message string) error {
	return &coreauth.Error{
		Code:       coreauth.ErrorCodeZeroOutput,
		Message:    message,
		HTTPStatus: http.StatusBadGateway,
		Retryable:  true,
	}
}
