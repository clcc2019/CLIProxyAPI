package executor

import (
	"fmt"
	"testing"
)

func TestCodexWebsocketResolveUsageEffortInheritsParent(t *testing.T) {
	sess := newCodexWebsocketSession("session", "reuse")
	sess.rememberResponseReasoningEffort([]byte(`{"response":{"id":"resp-high"}}`), "high")
	sess.rememberResponseReasoningEffort([]byte(`{"response":{"id":"resp-low"}}`), "low")

	tests := []struct {
		name           string
		body           string
		explicitEffort string
		fallbackEffort string
		want           string
	}{
		{name: "baseline only", body: `{}`, fallbackEffort: "xhigh", want: "xhigh"},
		{name: "inherit high", body: `{"previous_response_id":"resp-high"}`, fallbackEffort: "medium", want: "high"},
		{name: "inherit branch low", body: `{"previous_response_id":"resp-low"}`, fallbackEffort: "xhigh", want: "low"},
		{name: "explicit wins", body: `{"previous_response_id":"resp-high"}`, explicitEffort: "medium", fallbackEffort: "xhigh", want: "medium"},
		{name: "unknown parent uses baseline", body: `{"previous_response_id":"missing"}`, fallbackEffort: "medium", want: "medium"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codexWebsocketResolveUsageEffort(nil, sess, []byte(tt.body), tt.explicitEffort, tt.fallbackEffort); got != tt.want {
				t.Fatalf("resolved effort = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCodexWebsocketResponseEffortCacheIsBounded(t *testing.T) {
	sess := newCodexWebsocketSession("session", "reuse")
	for i := 0; i < codexWebsocketResponseEffortLimit+2; i++ {
		responseID := fmt.Sprintf("resp-%03d", i)
		sess.rememberResponseReasoningEffort([]byte(fmt.Sprintf(`{"response":{"id":%q}}`, responseID)), "high")
	}
	if got := sess.responseReasoningEffort("resp-000"); got != "" {
		t.Fatalf("oldest effort = %q, want evicted", got)
	}
	if got := sess.responseReasoningEffort("resp-002"); got != "high" {
		t.Fatalf("retained effort = %q, want high", got)
	}
}
