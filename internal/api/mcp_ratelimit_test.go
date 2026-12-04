package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/p1ngu/rmm/internal/config"
)

func TestMCPRateLimitDefaultsAndOverrides(t *testing.T) {
	s := &Server{cfg: &config.Config{}}
	if got := s.mcpTokenRateLimit(); got != defaultMCPTokenRateLimit {
		t.Fatalf("token limit default = %d, want %d", got, defaultMCPTokenRateLimit)
	}
	if got := s.mcpIPRateLimit(); got != defaultMCPIPRateLimit {
		t.Fatalf("ip limit default = %d, want %d", got, defaultMCPIPRateLimit)
	}
	s = &Server{cfg: &config.Config{MCPRateLimit: 7, MCPIPRateLimit: 9}}
	if s.mcpTokenRateLimit() != 7 || s.mcpIPRateLimit() != 9 {
		t.Fatalf("overrides not honoured: token=%d ip=%d", s.mcpTokenRateLimit(), s.mcpIPRateLimit())
	}
}

// Consumers behind one gateway share a source address. Their budgets must be
// separate: exhausting one token's budget must not 429 another token.
func TestMCPTokenBudgetIsPerTokenNotPerAddress(t *testing.T) {
	s := &Server{cfg: &config.Config{}}
	h := s.rateLimitByKey(2, s.mcpTokenKey)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	call := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.RemoteAddr = "203.0.113.10:4000" // the gateway: same address for everyone
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 2; i++ {
		if c := call("token-a"); c != http.StatusOK {
			t.Fatalf("token-a request %d = %d, want 200", i+1, c)
		}
	}
	if c := call("token-a"); c != http.StatusTooManyRequests {
		t.Fatalf("token-a over budget = %d, want 429", c)
	}
	if c := call("token-b"); c != http.StatusOK {
		t.Fatalf("token-b from the same address = %d, want 200 (budget must be per token)", c)
	}
}
