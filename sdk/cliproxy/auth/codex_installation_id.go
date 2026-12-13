package auth

import "strings"

// CodexInstallationID resolves the canonical installation ID carried by an
// auth record, accepting the legacy spellings used by imported profiles.
func CodexInstallationID(auth *Auth) string {
	if auth == nil {
		return ""
	}
	for _, key := range []string{
		"header:" + AuthFileCodexInstallationIDHeader,
		"header:x-codex-installation-id",
		AuthFileCodexInstallationIDHeader,
		"x-codex-installation-id",
		AuthFileCodexInstallationIDKey,
		"installation-id",
		"installationId",
		"codex_installation_id",
	} {
		if value := strings.TrimSpace(auth.Attributes[key]); value != "" {
			return value
		}
	}
	return CodexInstallationIDFromMetadata(auth.Metadata)
}

// CodexInstallationIDFromMetadata resolves an installation ID from a native
// auth document or an imported client_profile/client_features object.
func CodexInstallationIDFromMetadata(metadata map[string]any) string {
	value, ok := authFileClientProfileString(
		metadata,
		AuthFileCodexInstallationIDKey,
		"installation-id",
		"installationId",
		"codex_installation_id",
		AuthFileCodexInstallationIDHeader,
		"x-codex-installation-id",
		"header:"+AuthFileCodexInstallationIDHeader,
	)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

func codexCredentialIdentityValue(auth *Auth, keys ...string) string {
	if auth == nil {
		return ""
	}
	for _, key := range keys {
		if value := strings.TrimSpace(auth.Attributes[key]); value != "" {
			return value
		}
	}
	if value, ok := authFileMetadataFirstAnyString(auth.Metadata, keys...); ok {
		return strings.TrimSpace(value)
	}
	return ""
}
