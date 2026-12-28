package shopify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func lineEdges(ids ...string) []struct {
	Node LineItem `json:"node"`
} {
	out := make([]struct {
		Node LineItem `json:"node"`
	}, len(ids))
	for i, id := range ids {
		out[i].Node = LineItem{ID: id}
	}
	return out
}

// TestOrdersUpdatedSince_FetchesEveryLineOfLongOrders: an order whose lines
// do not fit the first page is completed with follow-up queries, so no line
// (and no sale) is dropped; page sizes keep each query under Shopify's
// 1,000-point cost limit.
func TestOrdersUpdatedSince_FetchesEveryLineOfLongOrders(t *testing.T) {
	var lineCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req graphQLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "query ReconcileOrders"):
			if !strings.Contains(req.Query, "orders(first: 5,") || !strings.Contains(req.Query, "lineItems(first: 20)") || !strings.Contains(req.Query, "customerJourneySummary") {
				t.Errorf("unexpected page sizes or selection:\n%s", req.Query)
			}
			var data ordersQueryData
			o := Order{ID: "gid://shopify/Order/1"}
			o.LineItems.Edges = lineEdges("L1", "L2")
			o.LineItems.PageInfo = PageInfo{HasNextPage: true, EndCursor: "c2"}
			data.Orders.Edges = append(data.Orders.Edges, struct {
				Cursor string `json:"cursor"`
				Node   Order  `json:"node"`
			}{Cursor: "o1", Node: o})
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case strings.Contains(req.Query, "query OrderLines"):
			lineCalls++
			if req.Variables["id"] != "gid://shopify/Order/1" {
				t.Errorf("lines fetched for %v", req.Variables["id"])
			}
			o := Order{}
			if req.Variables["cursor"] == "c2" {
				o.LineItems.Edges = lineEdges("L3")
				o.LineItems.PageInfo = PageInfo{HasNextPage: true, EndCursor: "c3"}
			} else {
				o.LineItems.Edges = lineEdges("L4")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"order": o}})
		default:
			t.Errorf("unexpected query %s", req.Query)
		}
	}))
	defer server.Close()

	orders, err := newClientWithBaseURL(server.Client(), server.URL, "t").OrdersUpdatedSince(t.Context(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range orders[0].Lines() {
		ids = append(ids, l.ID)
	}
	if strings.Join(ids, ",") != "L1,L2,L3,L4" || lineCalls != 2 {
		t.Errorf("lines %v after %d follow-up calls, want L1..L4 after 2", ids, lineCalls)
	}
}
