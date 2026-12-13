// Package interactions applies native Google Interactions thinking configuration.
package interactions

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Applier implements thinking.ProviderApplier for the native Interactions API.
type Applier struct{}

var _ thinking.ProviderApplier = (*Applier)(nil)

// NewApplier creates an Interactions thinking applier.
func NewApplier() *Applier {
	return &Applier{}
}

func init() {
	thinking.RegisterProvider("interactions", NewApplier())
}

// Apply writes thinking settings to native Interactions generation_config fields.
func (a *Applier) Apply(body []byte, config thinking.ThinkingConfig, modelInfo *registry.ModelInfo) ([]byte, error) {
	if config.Mode != thinking.ModeBudget && config.Mode != thinking.ModeLevel && config.Mode != thinking.ModeNone && config.Mode != thinking.ModeAuto {
		return body, nil
	}
	if len(body) == 0 || !gjson.ValidBytes(body) {
		body = []byte(`{}`)
	}

	summaries, hasSummaries := originalInteractionsThinkingSummaries(body)
	includeThoughts, hasIncludeThoughts := originalInteractionsIncludeThoughts(body)
	result := stripInteractionsThinkingFields(body)

	switch config.Mode {
	case thinking.ModeLevel:
		result = applyInteractionsLevel(result, string(config.Level), modelInfo, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
	case thinking.ModeBudget:
		result = applyInteractionsBudget(result, config.Budget, modelInfo, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
	case thinking.ModeAuto:
		result = restoreInteractionsThinkingSummaries(result, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
	case thinking.ModeNone:
		if config.Level != "" {
			result = applyInteractionsLevel(result, string(config.Level), modelInfo, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
		} else if config.Budget > 0 {
			result = applyInteractionsBudget(result, config.Budget, modelInfo, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
		}
	}
	return result, nil
}

func applyInteractionsBudget(body []byte, budget int, modelInfo *registry.ModelInfo, summaries string, hasSummaries bool, includeThoughts, hasIncludeThoughts bool) []byte {
	level, ok := thinking.ConvertBudgetToLevel(budget)
	if !ok {
		return restoreInteractionsThinkingSummaries(body, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
	}
	switch level {
	case string(thinking.LevelNone), string(thinking.LevelAuto):
		return restoreInteractionsThinkingSummaries(body, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
	default:
		return applyInteractionsLevel(body, level, modelInfo, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
	}
}

func applyInteractionsLevel(body []byte, level string, modelInfo *registry.ModelInfo, summaries string, hasSummaries bool, includeThoughts, hasIncludeThoughts bool) []byte {
	if level = normalizeInteractionsLevel(level, modelInfo); level != "" {
		body, _ = sjson.SetBytes(body, "generation_config.thinking_level", level)
	}
	return restoreInteractionsThinkingSummaries(body, summaries, hasSummaries, includeThoughts, hasIncludeThoughts)
}

func stripInteractionsThinkingFields(body []byte) []byte {
	for _, path := range []string{
		"generation_config.thinking_level",
		"generation_config.thinkingLevel",
		"generation_config.thinking_budget",
		"generation_config.thinkingBudget",
		"generation_config.thinking_summaries",
		"generation_config.thinkingSummaries",
		"generation_config.thinking_config",
		"generation_config.thinkingConfig",
		"generationConfig.thinkingLevel",
		"generationConfig.thinking_level",
		"generationConfig.thinkingBudget",
		"generationConfig.thinking_budget",
		"generationConfig.thinkingSummaries",
		"generationConfig.thinking_summaries",
		"generationConfig.thinkingConfig",
	} {
		body, _ = sjson.DeleteBytes(body, path)
	}
	return body
}

func restoreInteractionsThinkingSummaries(body []byte, summaries string, hasSummaries bool, includeThoughts, hasIncludeThoughts bool) []byte {
	if hasSummaries {
		body, _ = sjson.SetBytes(body, "generation_config.thinking_summaries", summaries)
		return body
	}
	if hasIncludeThoughts {
		value := "none"
		if includeThoughts {
			value = "auto"
		}
		body, _ = sjson.SetBytes(body, "generation_config.thinking_summaries", value)
	}
	return body
}

func originalInteractionsThinkingSummaries(body []byte) (string, bool) {
	for _, path := range []string{"generation_config.thinking_summaries", "generation_config.thinkingSummaries"} {
		value := gjson.GetBytes(body, path)
		if value.Type != gjson.String {
			continue
		}
		switch normalized := strings.ToLower(strings.TrimSpace(value.String())); normalized {
		case "auto", "none":
			return normalized, true
		}
	}
	return "", false
}

func originalInteractionsIncludeThoughts(body []byte) (bool, bool) {
	for _, path := range []string{
		"generation_config.thinking_config.include_thoughts",
		"generation_config.thinking_config.includeThoughts",
		"generation_config.thinkingConfig.include_thoughts",
		"generation_config.thinkingConfig.includeThoughts",
	} {
		switch value := gjson.GetBytes(body, path); value.Type {
		case gjson.True:
			return true, true
		case gjson.False:
			return false, true
		}
	}
	return false, false
}

func normalizeInteractionsLevel(level string, modelInfo *registry.ModelInfo) string {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" || level == string(thinking.LevelNone) || level == string(thinking.LevelAuto) {
		return ""
	}
	if modelInfo != nil && modelInfo.Thinking != nil && len(modelInfo.Thinking.Levels) > 0 {
		for _, candidate := range modelInfo.Thinking.Levels {
			if strings.EqualFold(candidate, level) {
				return strings.ToLower(candidate)
			}
		}
		return strings.ToLower(modelInfo.Thinking.Levels[len(modelInfo.Thinking.Levels)-1])
	}
	switch level {
	case string(thinking.LevelMax), string(thinking.LevelUltra), string(thinking.LevelXHigh):
		return string(thinking.LevelHigh)
	default:
		return level
	}
}
