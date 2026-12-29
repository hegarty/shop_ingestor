package shopify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// AdminAPIVersion pins the Shopify Admin API version this client targets.
// Bump deliberately, not automatically — Shopify's versioned API means an
// old pin keeps working (for a supported window) rather than breaking
// silently on Shopify's release cadence. 2026-10: the line fields used
// for per-item sales (priceAfterAllDiscountsBeforeTaxesSet) and the same
// version shop_product_portfolio reads the catalog with.
const AdminAPIVersion = "2026-10"

// Client queries Shopify's Admin GraphQL API for reconciliation — the
// authoritative source used to repair missed webhooks, catch up after
// downtime, and correct for Shopify's own eventual consistency. See
// shop_docs/docs/architecture.md's "webhooks = low latency, Shopify API =
// authoritative reconciliation" split.
type Client struct {
	httpClient *http.Client
	baseURL    string // https://<shop>.myshopify.com/admin/api/<version>/graphql.json — overridable for tests
	tokens     TokenSource
	sleep      func(context.Context, time.Duration) error // waits out throttling; replaced in tests
}

func NewClient(httpClient *http.Client, shopDomain string, tokens TokenSource) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		httpClient: httpClient,
		baseURL:    fmt.Sprintf("https://%s/admin/api/%s/graphql.json", shopDomain, AdminAPIVersion),
		tokens:     tokens,
		sleep:      sleepCtx,
	}
}

// newClientWithBaseURL is used by tests to point at an httptest.Server
// instead of a real Shopify domain.
func newClientWithBaseURL(httpClient *http.Client, baseURL, accessToken string) *Client {
	return &Client{httpClient: httpClient, baseURL: baseURL, tokens: StaticToken(accessToken), sleep: sleepCtx}
}

type graphQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type graphQLResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string `json:"message"`
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	} `json:"errors"`
}

// Throttling. Shopify answers a query its cost bucket can't cover yet with
// a THROTTLED GraphQL error (or HTTP 429); the bucket refills at a fixed
// rate, so waiting and retrying the same query succeeds. A backfill pages
// through every order back to the store's start and reaches the limit;
// without this, one throttled page failed the whole run.
const maxThrottleRetries = 6

// throttleBackoff is the wait before the nth retry: 2s doubling to 30s,
// about 90 seconds in all.
func throttleBackoff(n int) time.Duration {
	d := 2 * time.Second << (n - 1)
	if d > 30*time.Second || d <= 0 {
		d = 30 * time.Second
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// throttled reports whether a 200 response is Shopify's THROTTLED error.
func throttled(body []byte) bool {
	var r graphQLResponse
	if json.Unmarshal(body, &r) != nil {
		return false
	}
	for _, e := range r.Errors {
		if e.Extensions.Code == "THROTTLED" {
			return true
		}
	}
	return false
}

// Query cost. Shopify rejects a query whose requested cost exceeds 1,000
// points, and a connection costs `first` × its node's cost. A line costs
// roughly ten points (variant, product, four money bags, its discount
// allocations), so a page of OrdersPageSize orders with LinesPageSize lines
// each stays well under the limit. An order with more lines than that is
// completed with orderLinesQuery, LinesPageSize lines at a time.
const (
	OrdersPageSize = 5
	LinesPageSize  = 20
)

// lineFields is the line item selection every query uses.
const lineFields = `
          id
          title
          quantity
          currentQuantity
          sku
          variantTitle
          variant { id }
          product { id }
          originalUnitPriceSet { shopMoney { amount currencyCode } }
          originalTotalSet { shopMoney { amount currencyCode } }
          discountedTotalSet { shopMoney { amount currencyCode } }
          priceAfterAllDiscountsBeforeTaxesSet { shopMoney { amount currencyCode } }
          discountAllocations { allocatedAmountSet { shopMoney { amount currencyCode } } }`

// orderFields is the order selection every query uses (with the first
// page of lines).
const orderFields = `
    id
    name
    createdAt
    updatedAt
    processedAt
    tags
    displayFinancialStatus
    displayFulfillmentStatus
    currentShippingPriceSet { shopMoney { amount currencyCode } }
    currentTotalTaxSet { shopMoney { amount currencyCode } }
    currentTotalPriceSet { shopMoney { amount currencyCode } }
    totalRefundedSet { shopMoney { amount currencyCode } }
    totalRefundedShippingSet { shopMoney { amount currencyCode } }
    cartDiscountAmountSet { shopMoney { amount currencyCode } }
    customerJourneySummary {
      ready
      lastVisit {
        source
        sourceType
        occurredAt
        referrerUrl
        landingPage
        utmParameters { source medium campaign content term }
      }
    }
    lineItems(first: ` + "%d" + `) {
      edges { node {` + lineFields + `
      } }
      pageInfo { hasNextPage endCursor }
    }`

// ordersQuery fetches orders updated since a given time, one page at a
// time. `query: "updated_at:>..."` and cursor-based pagination match
// Shopify's documented pattern
// (https://shopify.dev/docs/api/admin-graphql/latest/queries/orders).
var ordersQuery = fmt.Sprintf(`
query ReconcileOrders($cursor: String, $filter: String!) {
  orders(first: %d, after: $cursor, query: $filter, sortKey: UPDATED_AT) {
    edges {
      cursor
      node {`+orderFields+`
      }
    }
    pageInfo { hasNextPage endCursor }
  }
}`, OrdersPageSize, LinesPageSize)

type ordersQueryData struct {
	Orders struct {
		Edges []struct {
			Cursor string `json:"cursor"`
			Node   Order  `json:"node"`
		} `json:"edges"`
		PageInfo struct {
			HasNextPage bool   `json:"hasNextPage"`
			EndCursor   string `json:"endCursor"`
		} `json:"pageInfo"`
	} `json:"orders"`
}

// orderQuery fetches a single order by its GID, with the same field
// selection as ordersQuery. Webhook payloads are REST-shaped (different
// field names/derivation than this GraphQL schema — see
// shop_docs/docs/event-model.md), so rather than maintaining two divergent
// normalization paths, the webhook consumer treats a webhook as a change
// notification and re-fetches current state here, through the one
// normalization path (normalize.FromShopifyOrder) that's actually verified
// against Shopify's GraphQL schema.
var orderQuery = fmt.Sprintf(`
query GetOrder($id: ID!) {
  order(id: $id) {`+orderFields+`
  }
}`, LinesPageSize)

// orderLinesQuery fetches the next page of one order's lines.
var orderLinesQuery = fmt.Sprintf(`
query OrderLines($id: ID!, $cursor: String) {
  order(id: $id) {
    lineItems(first: %d, after: $cursor) {
      edges { node {`+lineFields+`
      } }
      pageInfo { hasNextPage endCursor }
    }
  }
}`, LinesPageSize)

type orderQueryData struct {
	Order *Order `json:"order"`
}

// OrderByID fetches one order's current state by its GID
// (gid://shopify/Order/123), with all of its lines.
func (c *Client) OrderByID(ctx context.Context, gid string) (Order, error) {
	var data orderQueryData
	if err := c.do(ctx, orderQuery, map[string]any{"id": gid}, &data); err != nil {
		return Order{}, err
	}
	if data.Order == nil {
		return Order{}, fmt.Errorf("shopify: order %s not found", gid)
	}
	o := *data.Order
	if err := c.completeLines(ctx, &o); err != nil {
		return Order{}, err
	}
	return o, nil
}

// completeLines fetches the rest of an order's lines when the first page
// did not hold them all, so no line is silently dropped.
func (c *Client) completeLines(ctx context.Context, o *Order) error {
	for o.LineItems.PageInfo.HasNextPage {
		var data orderQueryData
		if err := c.do(ctx, orderLinesQuery, map[string]any{"id": o.ID, "cursor": o.LineItems.PageInfo.EndCursor}, &data); err != nil {
			return fmt.Errorf("shopify: lines of order %s: %w", o.ID, err)
		}
		if data.Order == nil {
			return fmt.Errorf("shopify: order %s not found while fetching its lines", o.ID)
		}
		o.LineItems.Edges = append(o.LineItems.Edges, data.Order.LineItems.Edges...)
		o.LineItems.PageInfo = data.Order.LineItems.PageInfo
	}
	return nil
}

// OrdersUpdatedSince fetches every order updated at or after `since`,
// paginating internally. `since` should include an overlap window (not
// exactly the last successful sync time) to absorb clock skew and
// Shopify's own eventual consistency — see
// shop_docs/docs/architecture.md's reconciliation section.
func (c *Client) OrdersUpdatedSince(ctx context.Context, since time.Time) ([]Order, error) {
	filter := fmt.Sprintf("updated_at:>='%s'", since.UTC().Format(time.RFC3339))

	var (
		all    []Order
		cursor *string
	)
	for {
		var data ordersQueryData
		if err := c.do(ctx, ordersQuery, map[string]any{"cursor": cursor, "filter": filter}, &data); err != nil {
			return nil, err
		}
		for _, edge := range data.Orders.Edges {
			o := edge.Node
			if err := c.completeLines(ctx, &o); err != nil {
				return nil, err
			}
			all = append(all, o)
		}
		if !data.Orders.PageInfo.HasNextPage {
			break
		}
		next := data.Orders.PageInfo.EndCursor
		cursor = &next
	}
	return all, nil
}

func (c *Client) do(ctx context.Context, query string, variables map[string]any, out any) error {
	reqBody, err := json.Marshal(graphQLRequest{Query: query, Variables: variables})
	if err != nil {
		return fmt.Errorf("shopify: marshal request: %w", err)
	}

	// One retry with a fresh token if Shopify says the token is no longer
	// valid (revoked or expired early); up to maxThrottleRetries waits when
	// it is throttling.
	refreshed, retries := false, 0
	for {
		status, body, err := c.post(ctx, reqBody)
		if err != nil {
			return err
		}
		if status == http.StatusUnauthorized && !refreshed {
			refreshed = true
			c.tokens.Invalidate()
			continue
		}
		if (status == http.StatusTooManyRequests || (status == http.StatusOK && throttled(body))) && retries < maxThrottleRetries {
			retries++
			sleep := c.sleep
			if sleep == nil {
				sleep = sleepCtx
			}
			if err := sleep(ctx, throttleBackoff(retries)); err != nil {
				return fmt.Errorf("shopify: waiting out throttling: %w", err)
			}
			continue
		}
		if status != http.StatusOK {
			return fmt.Errorf("shopify: unexpected status %d: %s", status, truncate(body, 500))
		}
		return decode(body, out)
	}
}

func (c *Client) post(ctx context.Context, reqBody []byte) (int, []byte, error) {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(reqBody))
	if err != nil {
		return 0, nil, fmt.Errorf("shopify: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Shopify-Access-Token", token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("shopify: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("shopify: read response: %w", err)
	}
	return resp.StatusCode, body, nil
}

func decode(body []byte, out any) error {
	var gqlResp graphQLResponse
	if err := json.Unmarshal(body, &gqlResp); err != nil {
		return fmt.Errorf("shopify: decode response: %w", err)
	}
	if len(gqlResp.Errors) > 0 {
		return fmt.Errorf("shopify: graphql error: %s", gqlResp.Errors[0].Message)
	}
	if err := json.Unmarshal(gqlResp.Data, out); err != nil {
		return fmt.Errorf("shopify: decode data: %w", err)
	}
	return nil
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}
