package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
)

func TestGatewayRouteTokenSourceSuppliesAndRotatesBearerHeader(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	var n atomic.Int32
	route := GatewayRoute{
		Server: srv.URL,
		TokenSource: func(context.Context) (string, error) {
			return fmt.Sprintf("oidc-jwt-%d", n.Add(1)), nil
		},
	}
	zero := 0
	spec := config.ModelSpec{Provider: "openai", Model: "gpt-4o", MaxRetries: &zero}
	ctx := WithGateway(context.Background(), route)
	client, err := BuildContext(ctx, spec)
	if err != nil {
		t.Fatalf("BuildContext: %v", err)
	}
	for i := range 2 {
		if _, err := client.ToolChat(ctx, []llms.Message{{Role: llms.RoleUser, Content: "hi"}}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "Bearer oidc-jwt-1" || seen[1] != "Bearer oidc-jwt-2" {
		t.Fatalf("Authorization headers = %v, want [Bearer oidc-jwt-1 Bearer oidc-jwt-2]", seen)
	}
}

func TestGatewayRouteTokenSourceErrorFailsWithoutSendingSentinel(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be reached", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	route := GatewayRoute{
		Server: srv.URL,
		TokenSource: func(context.Context) (string, error) {
			return "", errors.New("no GitHub OIDC token is available")
		},
	}
	zero := 0
	spec := config.ModelSpec{Provider: ProviderNitpick, Model: "openai:gpt-4o", MaxRetries: &zero}
	ctx := WithGateway(context.Background(), route)
	client, err := BuildContext(ctx, spec)
	if err != nil {
		t.Fatalf("BuildContext: %v", err)
	}
	_, err = client.ToolChat(ctx, []llms.Message{{Role: llms.RoleUser, Content: "hi"}})
	if err == nil || !strings.Contains(err.Error(), "no GitHub OIDC token is available") {
		t.Fatalf("err = %v, want token source error", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("server received %d requests after token source error, want 0", hits.Load())
	}
}
