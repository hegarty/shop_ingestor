package shopify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// RequiredScopes are the scopes the ingestor's Shopify app must hold. A
// token without them, or with any write_ scope, is refused: the ingestor
// only ever reads Shopify. read_products is needed for the variant and
// product IDs on order lines; without it every order query was refused,
// which the first deployment only found on the first query (2026-12-29).
var RequiredScopes = []string{"read_orders", "read_products"}

// TokenSource supplies an Admin API access token.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	// Invalidate drops a cached token (after Shopify answered 401).
	Invalidate()
}

// StaticToken is a fixed token (tests and local development).
type StaticToken string

func (s StaticToken) Token(context.Context) (string, error) { return string(s), nil }
func (StaticToken) Invalidate()                             {}

var shopDomainRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.myshopify\.com$`)

// ClientCredentials exchanges the app's client ID and secret for a
// short-lived Admin API token (Shopify's client credentials grant, as
// shop_backup and shop_product_portfolio use) and caches it until shortly
// before it expires.
type ClientCredentials struct {
	ClientID, ClientSecret string
	endpoint               string
	http                   *http.Client
	now                    func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
	scopes  string // as granted with the current token
}

// NewClientCredentials builds a token source for a shop.
func NewClientCredentials(httpClient *http.Client, shopDomain, clientID, clientSecret string) (*ClientCredentials, error) {
	if !shopDomainRe.MatchString(shopDomain) {
		return nil, fmt.Errorf("shopify: invalid shop domain %q", shopDomain)
	}
	return newClientCredentialsAt(httpClient, fmt.Sprintf("https://%s/admin/oauth/access_token", shopDomain), clientID, clientSecret), nil
}

func newClientCredentialsAt(httpClient *http.Client, endpoint, clientID, clientSecret string) *ClientCredentials {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &ClientCredentials{ClientID: clientID, ClientSecret: clientSecret, endpoint: endpoint, http: httpClient, now: time.Now}
}

// refreshBefore renews a token this long before it expires.
const refreshBefore = 10 * time.Minute

// Token returns the cached token, exchanging for a new one when there is
// none or it expires within refreshBefore.
func (c *ClientCredentials) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.now().Add(refreshBefore).Before(c.expires) {
		return c.token, nil
	}
	tok, ttl, scopes, err := c.exchange(ctx)
	if err != nil {
		return "", err
	}
	c.token, c.expires, c.scopes = tok, c.now().Add(ttl), scopes
	return tok, nil
}

// Scopes returns the scopes granted with the most recent token, for the
// start-up log: what the store actually approved, not what the app asks
// for.
func (c *ClientCredentials) Scopes() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scopes
}

// Invalidate drops the cached token.
func (c *ClientCredentials) Invalidate() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

func (c *ClientCredentials) exchange(ctx context.Context) (string, time.Duration, string, error) {
	if c.ClientID == "" || c.ClientSecret == "" {
		return "", 0, "", errors.New("shopify: empty client ID or secret")
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.ClientID}, "client_secret": {c.ClientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, "", fmt.Errorf("shopify: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL carries no secret, but keep errors short
		}
		return "", 0, "", fmt.Errorf("shopify: token exchange request failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", 0, "", fmt.Errorf("shopify: read token response: %w", err)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	if res.StatusCode != http.StatusOK || body.AccessToken == "" {
		msg := fmt.Sprintf("shopify: token exchange failed: HTTP %d", res.StatusCode)
		if body.Error != "" {
			msg += ": " + body.Error
		}
		return "", 0, "", errors.New(msg)
	}
	if err := CheckScopes(body.Scope); err != nil {
		return "", 0, "", err
	}
	ttl := time.Duration(body.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour // unknown lifetime: re-exchange hourly rather than trust it forever
	}
	return body.AccessToken, ttl, body.Scope, nil
}

// CheckScopes verifies a granted scope list: every required scope is
// present and no write scope is.
func CheckScopes(granted string) error {
	have := map[string]bool{}
	var writes []string
	for _, s := range strings.FieldsFunc(granted, func(r rune) bool { return r == ',' || r == ' ' }) {
		have[s] = true
		if strings.HasPrefix(s, "write_") {
			writes = append(writes, s)
		}
	}
	if len(writes) > 0 {
		return fmt.Errorf("shopify: the app was granted write scopes %v; shop_ingestor must be read-only, remove them from the app", writes)
	}
	var missing []string
	for _, s := range RequiredScopes {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("shopify: the app is missing scopes %v (granted %q)", missing, granted)
	}
	return nil
}
