package auth

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/auth/codex"
)

func TestCodexAuthenticatorRefreshLeadIsFiveMinutes(t *testing.T) {
	authenticator := NewCodexAuthenticator()
	lead := authenticator.RefreshLead()
	if lead == nil {
		t.Fatal("RefreshLead() = nil, want 5 minutes")
	}
	if got, want := *lead, 5*time.Minute; got != want {
		t.Fatalf("RefreshLead() = %s, want %s", got, want)
	}
}

func TestBuildAuthRecordDoesNotPersistDefaultClientProfileWhenUnset(t *testing.T) {
	authenticator := NewCodexAuthenticator()
	authSvc := &codex.CodexAuth{}
	bundle := &codex.CodexAuthBundle{
		TokenData: codex.CodexTokenData{
			Email:        "codex@example.com",
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
		},
		LastRefresh: "2026-03-31T00:00:00Z",
	}

	record, err := authenticator.buildAuthRecord(authSvc, bundle, nil)
	if err != nil {
		t.Fatalf("buildAuthRecord() error = %v", err)
	}

	if _, exists := record.Metadata["installation_id"]; exists {
		t.Fatal("installation ID must not be synthesized")
	}
	if _, ok := record.Metadata["originator"]; ok {
		t.Fatal("Metadata[originator] should not persist default originator")
	}
	if _, ok := record.Metadata["user_agent"]; ok {
		t.Fatal("Metadata[user_agent] should not persist default user agent")
	}
	if got := record.Attributes["header:X-Codex-Installation-Id"]; got != "" {
		t.Fatal("installation header must not be synthesized")
	}
	if _, ok := record.Attributes["header:Originator"]; ok {
		t.Fatal("Attributes[header:Originator] should not persist default originator")
	}
	if _, ok := record.Attributes["header:User-Agent"]; ok {
		t.Fatal("Attributes[header:User-Agent] should not persist default user agent")
	}
}

func TestNewCodexClientFeaturesUsesMetadataOverrides(t *testing.T) {
	features := NewCodexClientFeatures(map[string]string{
		"installation_id": "install-1",
		"originator":      "codex_vscode",
		"user_agent":      "codex_vscode/1.2.3",
	})

	if features.InstallationID != "install-1" {
		t.Fatalf("InstallationID = %q, want install-1", features.InstallationID)
	}
	if features.Originator != "codex_vscode" {
		t.Fatalf("Originator = %q, want codex_vscode", features.Originator)
	}
	if features.UserAgent != "codex_vscode/1.2.3" {
		t.Fatalf("UserAgent = %q, want override", features.UserAgent)
	}
	if !features.InstallationExplicit || !features.OriginatorExplicit || !features.UserAgentExplicit {
		t.Fatalf("explicit flags = installation:%v originator:%v user_agent:%v, want all true", features.InstallationExplicit, features.OriginatorExplicit, features.UserAgentExplicit)
	}
}

func TestBuildAuthRecordPersistsPlanTypeFromTokenData(t *testing.T) {
	authenticator := NewCodexAuthenticator()
	authSvc := &codex.CodexAuth{}
	bundle := &codex.CodexAuthBundle{
		TokenData: codex.CodexTokenData{
			Email:        "codex@example.com",
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			AccountID:    "account-123",
			PlanType:     "plus",
		},
		LastRefresh: "2026-03-31T00:00:00Z",
	}

	record, err := authenticator.buildAuthRecord(authSvc, bundle, nil)
	if err != nil {
		t.Fatalf("buildAuthRecord() error = %v", err)
	}

	if got, _ := record.Metadata["plan_type"].(string); got != "plus" {
		t.Fatalf("Metadata[plan_type] = %q, want plus", got)
	}
	if got := record.Attributes["plan_type"]; got != "plus" {
		t.Fatalf("Attributes[plan_type] = %q, want plus", got)
	}
}

func TestBuildAuthRecordDefaultsMissingPlanTypeToFree(t *testing.T) {
	authenticator := NewCodexAuthenticator()
	authSvc := &codex.CodexAuth{}
	bundle := &codex.CodexAuthBundle{
		TokenData: codex.CodexTokenData{
			Email:        "codex@example.com",
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			AccountID:    "account-123",
		},
		LastRefresh: "2026-03-31T00:00:00Z",
	}

	record, err := authenticator.buildAuthRecord(authSvc, bundle, nil)
	if err != nil {
		t.Fatalf("buildAuthRecord() error = %v", err)
	}

	if got, _ := record.Metadata["plan_type"].(string); got != codex.DefaultPlanType {
		t.Fatalf("Metadata[plan_type] = %q, want %q", got, codex.DefaultPlanType)
	}
	if got := record.Attributes["plan_type"]; got != codex.DefaultPlanType {
		t.Fatalf("Attributes[plan_type] = %q, want %q", got, codex.DefaultPlanType)
	}
	storage, ok := record.Storage.(*codex.CodexTokenStorage)
	if !ok || storage == nil {
		t.Fatalf("record.Storage = %T, want *codex.CodexTokenStorage", record.Storage)
	}
	if storage.PlanType != codex.DefaultPlanType {
		t.Fatalf("storage.PlanType = %q, want %q", storage.PlanType, codex.DefaultPlanType)
	}
}
