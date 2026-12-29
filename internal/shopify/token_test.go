package shopify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func tokenServer(t *testing.T, scope string, expiresIn int, exchanges *int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != "id" || r.Form.Get("client_secret") != "shh" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		}
		n := atomic.AddInt32(exchanges, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok" + string(rune('0'+n)), "scope": scope, "expires_in": expiresIn})
	}))
}

// TestClientCredentials_ExchangesCachesAndRefreshes: the app's client ID
// and secret are exchanged for a token, which is reused until ten minutes
// before it expires and re-exchanged after Invalidate.
func TestClientCredentials_ExchangesCachesAndRefreshes(t *testing.T) {
	var n int32
	srv := tokenServer(t, "read_orders,read_products", 3600, &n)
	defer srv.Close()
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	cc := newClientCredentialsAt(srv.Client(), srv.URL, "id", "shh")
	cc.now = func() time.Time { return now }

	tok, err := cc.Token(t.Context())
	if err != nil || tok != "tok1" {
		t.Fatalf("first token %q, %v", tok, err)
	}
	now = now.Add(49 * time.Minute)
	if cc.Scopes() != "read_orders,read_products" {
		t.Errorf("granted scopes not kept: %q", cc.Scopes())
	}
	if tok, _ = cc.Token(t.Context()); tok != "tok1" || n != 1 {
		t.Errorf("token not reused before expiry: %q after %d exchanges", tok, n)
	}
	now = now.Add(2 * time.Minute) // within ten minutes of expiry
	if tok, _ = cc.Token(t.Context()); tok != "tok2" {
		t.Errorf("token not refreshed near expiry: %q", tok)
	}
	cc.Invalidate()
	if tok, _ = cc.Token(t.Context()); tok != "tok3" {
		t.Errorf("token not refreshed after Invalidate: %q", tok)
	}
}

// TestClientCredentials_RefusesWrongScopesAndBadCredentials: a token
// without read_orders or read_products, or with any write scope, is refused; a rejected
// exchange reports Shopify's error without echoing the secret.
func TestClientCredentials_RefusesWrongScopesAndBadCredentials(t *testing.T) {
	for scope, want := range map[string]string{
		"read_products":                          "missing scopes [read_orders]",
		"read_orders":                            "missing scopes [read_products]",
		"read_orders,read_products,write_orders": "write scopes [write_orders]",
	} {
		var n int32
		srv := tokenServer(t, scope, 3600, &n)
		_, err := newClientCredentialsAt(srv.Client(), srv.URL, "id", "shh").Token(t.Context())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("scope %q: %v, want %q", scope, err, want)
		}
	}
	var n int32
	srv := tokenServer(t, "read_orders,read_products", 3600, &n)
	defer srv.Close()
	_, err := newClientCredentialsAt(srv.Client(), srv.URL, "id", "wrong-secret").Token(t.Context())
	if err == nil || !strings.Contains(err.Error(), "HTTP 401: invalid_client") || strings.Contains(err.Error(), "wrong-secret") {
		t.Errorf("bad credentials: %v", err)
	}
	if _, err := NewClientCredentials(nil, "evil.example.com", "id", "shh"); err == nil {
		t.Error("a non-myshopify domain should be refused")
	}
}

type countingTokens struct {
	tokens      []string
	invalidated int
}

func (c *countingTokens) Token(context.Context) (string, error) { return c.tokens[c.invalidated], nil }
func (c *countingTokens) Invalidate()                           { c.invalidated++ }

// TestClient_RetriesOnceWithAFreshTokenAfter401: Shopify rejecting a token
// (revoked or expired early) gets one retry with a newly exchanged token.
func TestClient_RetriesOnceWithAFreshTokenAfter401(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-Shopify-Access-Token")
		seen = append(seen, tok)
		if tok != "fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"order":{"id":"gid://shopify/Order/1"}}}`))
	}))
	defer srv.Close()
	tokens := &countingTokens{tokens: []string{"stale", "fresh", "never"}}
	c := &Client{httpClient: srv.Client(), baseURL: srv.URL, tokens: tokens}
	o, err := c.OrderByID(t.Context(), "gid://shopify/Order/1")
	if err != nil || o.ID != "gid://shopify/Order/1" {
		t.Fatalf("%+v, %v", o, err)
	}
	if strings.Join(seen, ",") != "stale,fresh" || tokens.invalidated != 1 {
		t.Errorf("tokens sent %v, invalidated %d", seen, tokens.invalidated)
	}

	tokens = &countingTokens{tokens: []string{"a", "b", "c"}}
	c.tokens = tokens
	if _, err := c.OrderByID(t.Context(), "gid://shopify/Order/1"); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Errorf("a second 401 should fail: %v", err)
	}
}
