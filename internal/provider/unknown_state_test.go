package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloud-infinitecompute/terraform-provider-infinitecompute/internal/api"
)

// A state this version doesn't know ends the wait at its timeout.
func TestAnUnknownStateDoesNotHang(t *testing.T) {
	old := pollEvery
	pollEvery = 5 * time.Millisecond
	defer func() { pollEvery = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "x", "name": "x", "status": "new_state", "size_gb": 10, "attached_to": []string{},
			"created_at": "2026-01-01T00:00:00Z",
		})
	}))
	defer srv.Close()
	c, err := api.New(srv.URL, "k", "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, timeout := context.Background(), 100*time.Millisecond

	if _, err := waitVolume(ctx, c, "x", timeout, "available"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("volume: got %v", err)
	}
	r := &serverResource{c: c}
	if err := r.setPower(ctx, "x", running, timeout); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("server: got %v", err)
	}
	s, err := c.Server(ctx, "x")
	if err != nil {
		t.Fatal(err)
	}
	var m serverModel
	fill(&m, s)
	if m.Status.ValueString() != "new_state" {
		t.Fatalf("status: got %s", m.Status)
	}
}
