package shopify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOrdersUpdatedSince_PaginatesAndSendsAccessToken(t *testing.T) {
	pageCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Shopify-Access-Token"); got != "test-token" {
			t.Errorf("access token header = %q, want test-token", got)
		}

		var req graphQLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}

		pageCount++
		hasNext := pageCount == 1

		resp := struct {
			Data ordersQueryData `json:"data"`
		}{}
		resp.Data.Orders.Edges = []struct {
			Cursor string `json:"cursor"`
			Node   Order  `json:"node"`
		}{
			{Cursor: "c1", Node: Order{ID: "gid://shopify/Order/1", Name: "#1001"}},
		}
		resp.Data.Orders.PageInfo.HasNextPage = hasNext
		if hasNext {
			resp.Data.Orders.PageInfo.EndCursor = "c1"
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := newClientWithBaseURL(server.Client(), server.URL, "test-token")

	orders, err := client.OrdersUpdatedSince(t.Context(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("OrdersUpdatedSince: %v", err)
	}
	if len(orders) != 2 {
		t.Fatalf("got %d orders across pages, want 2", len(orders))
	}
	if pageCount != 2 {
		t.Errorf("expected 2 pages fetched, got %d", pageCount)
	}
}

func TestOrdersUpdatedSince_GraphQLError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[{"message":"Field 'nope' doesn't exist on type 'Order'"}]}`))
	}))
	defer server.Close()

	client := newClientWithBaseURL(server.Client(), server.URL, "test-token")
	if _, err := client.OrdersUpdatedSince(t.Context(), time.Now()); err == nil {
		t.Fatal("expected error from GraphQL error response")
	}
}

// TestClient_WaitsOutThrottling: a THROTTLED GraphQL error or a 429 is
// retried after a growing wait instead of failing the run; a query that
// stays throttled fails after maxThrottleRetries waits, and a cancelled
// context stops the wait.
func TestClient_WaitsOutThrottling(t *testing.T) {
	var calls int
	answers := []func(w http.ResponseWriter){
		func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"errors":[{"message":"Throttled","extensions":{"code":"THROTTLED"}}]}`))
		},
		func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
		func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"data":{"order":{"id":"gid://shopify/Order/1"}}}`))
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := answers[min(calls, len(answers)-1)]
		calls++
		a(w)
	}))
	defer srv.Close()
	c := newClientWithBaseURL(srv.Client(), srv.URL, "tok")
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	o, err := c.OrderByID(t.Context(), "gid://shopify/Order/1")
	if err != nil || o.ID != "gid://shopify/Order/1" {
		t.Fatalf("%+v, %v", o, err)
	}
	if calls != 3 || len(waits) != 2 || waits[0] != 2*time.Second || waits[1] != 4*time.Second {
		t.Errorf("calls %d, waits %v", calls, waits)
	}

	calls, waits = 0, nil
	answers = answers[:1]
	if _, err := c.OrderByID(t.Context(), "gid://shopify/Order/1"); err == nil || !strings.Contains(err.Error(), "Throttled") {
		t.Errorf("a query that stays throttled should fail: %v", err)
	}
	if calls != maxThrottleRetries+1 || waits[len(waits)-1] != 30*time.Second {
		t.Errorf("calls %d, waits %v", calls, waits)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.sleep = sleepCtx
	if _, err := c.OrderByID(ctx, "gid://shopify/Order/1"); err == nil {
		t.Error("a cancelled context should stop the wait")
	}
}
