package executor

import "testing"

func TestParseAntigravityCountTokensResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		want    int64
		wantErr bool
	}{
		{name: "zero", body: `{"totalTokens":0}`, want: 0},
		{name: "positive", body: `{"totalTokens":42}`, want: 42},
		{name: "whitespace", body: " \n {\"totalTokens\":17} \n ", want: 17},
		{name: "null error", body: `{"error":null,"totalTokens":9}`, want: 9},
		{name: "empty", body: "", wantErr: true},
		{name: "html", body: "<html>error</html>", wantErr: true},
		{name: "array", body: `[]`, wantErr: true},
		{name: "missing", body: `{}`, wantErr: true},
		{name: "null", body: `{"totalTokens":null}`, wantErr: true},
		{name: "string", body: `{"totalTokens":"42"}`, wantErr: true},
		{name: "negative", body: `{"totalTokens":-1}`, wantErr: true},
		{name: "fraction", body: `{"totalTokens":0.5}`, wantErr: true},
		{name: "overflow", body: `{"totalTokens":9223372036854775808}`, wantErr: true},
		{name: "in-band error", body: `{"error":{"message":"bad"}}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseAntigravityCountTokensResponse([]byte(tc.body))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("error = nil, count=%d", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("count=%d err=%v, want %d", got, err, tc.want)
			}
		})
	}
}
