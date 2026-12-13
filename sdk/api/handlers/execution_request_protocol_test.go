package handlers

import (
	"reflect"
	"testing"
)

func TestAdjustProvidersForEntryProtocol(t *testing.T) {
	tests := []struct {
		name        string
		handlerType string
		providers   []string
		want        []string
	}{
		{name: "interactions prefers native", handlerType: "interactions", providers: []string{"gemini", "vertex", "gemini-interactions"}, want: []string{"gemini-interactions", "gemini", "vertex"}},
		{name: "interactions keeps fallback", handlerType: "interactions", providers: []string{"gemini", "vertex"}, want: []string{"gemini", "vertex"}},
		{name: "supported endpoints retain native provider", handlerType: "openai", providers: []string{"gemini", "gemini-interactions", "vertex"}, want: []string{"gemini", "gemini-interactions", "vertex"}},
		{name: "unsupported endpoints exclude native provider", handlerType: "codex", providers: []string{"gemini", "gemini-interactions", "vertex"}, want: []string{"gemini", "vertex"}},
		{name: "unsupported endpoints can exhaust providers", handlerType: "gemini-cli", providers: []string{"gemini-interactions"}, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := adjustProvidersForEntryProtocol(tt.handlerType, tt.providers); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("adjustProvidersForEntryProtocol(%q, %v) = %v, want %v", tt.handlerType, tt.providers, got, tt.want)
			}
		})
	}
}
