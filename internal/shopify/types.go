// Package shopify holds the subset of Shopify's Admin GraphQL API shapes
// this platform actually uses, and the client for reconciliation queries.
// Field names and semantics are taken from Shopify's current schema
// (https://shopify.dev/docs/api/admin-graphql/latest/objects/Order), not
// assumed — see shop_docs/docs/event-model.md for the citations.
package shopify

// Money mirrors Shopify's MoneyV2 shape (the leaf of a MoneyBag).
type Money struct {
	Amount       string `json:"amount"`
	CurrencyCode string `json:"currencyCode"`
}

// MoneyBag mirrors Shopify's MoneyBag: shop-currency and presentment-
// currency views of the same amount. This platform only ever uses
// ShopMoney — the store's own currency — never the customer-facing
// presentment currency, since sales reporting is in the merchant's terms.
type MoneyBag struct {
	ShopMoney Money `json:"shopMoney"`
}

// LineItem is the subset of Shopify's LineItem needed to derive gross
// sales and discounts (see the derivation table in
// shop_docs/docs/event-model.md — Shopify has no order-level "pre-discount
// total" field, so this has to be summed from line items), and to tie a
// sale to the variant and SKU sold (per-item sales, shop_product_portfolio
// ADR 0011).
type LineItem struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Quantity           int      `json:"quantity"`           // units ordered, including refunded and removed
	OriginalTotalSet   MoneyBag `json:"originalTotalSet"`   // before any discount
	DiscountedTotalSet MoneyBag `json:"discountedTotalSet"` // after line-level discounts

	Variant              *Ref     `json:"variant"` // nil when the variant was deleted
	Product              *Ref     `json:"product"`
	SKU                  *string  `json:"sku"`
	VariantTitle         *string  `json:"variantTitle"`
	CurrentQuantity      int      `json:"currentQuantity"`      // excluding refunded and removed units
	OriginalUnitPriceSet MoneyBag `json:"originalUnitPriceSet"` // before discounts
	// DiscountAllocations are every discount allocated to the line,
	// order-level discounts included (totalDiscountSet excludes those).
	DiscountAllocations []DiscountAllocation `json:"discountAllocations"`
	// PriceAfterAllDiscountsBeforeTaxesSet is the line's net sales: after
	// every discount, excluding refunded and removed units, before tax.
	PriceAfterAllDiscountsBeforeTaxesSet MoneyBag `json:"priceAfterAllDiscountsBeforeTaxesSet"`
}

// Ref is a node reference ({ id }).
type Ref struct {
	ID string `json:"id"`
}

// DiscountAllocation is one discount's share of a line.
type DiscountAllocation struct {
	AllocatedAmountSet MoneyBag `json:"allocatedAmountSet"`
}

// CustomerJourneySummary is the customer's sessions before the order.
// Shopify fills it asynchronously: Ready is false until the attributed
// sessions exist, so a later re-fetch (reconciliation) completes it.
type CustomerJourneySummary struct {
	Ready     bool           `json:"ready"`
	LastVisit *CustomerVisit `json:"lastVisit"`
}

// CustomerVisit is one storefront session. SourceType is Shopify's
// MarketingTactic enum (AD, SEO, POST, NEWSLETTER, ...), nil when unknown.
// marketingEvent is not fetched: it needs the read_marketing_events scope.
type CustomerVisit struct {
	Source        string         `json:"source"`
	SourceType    *string        `json:"sourceType"`
	OccurredAt    string         `json:"occurredAt"`
	ReferrerURL   *string        `json:"referrerUrl"`
	LandingPage   *string        `json:"landingPage"`
	UTMParameters *UTMParameters `json:"utmParameters"`
}

// UTMParameters are the visit's UTM tags.
type UTMParameters struct {
	Source   *string `json:"source"`
	Medium   *string `json:"medium"`
	Campaign *string `json:"campaign"`
	Content  *string `json:"content"`
	Term     *string `json:"term"`
}

// Order is the subset of Shopify's Order object this platform normalizes.
type Order struct {
	ID                       string                  `json:"id"` // GID, e.g. "gid://shopify/Order/123"
	Name                     string                  `json:"name"`
	CreatedAt                string                  `json:"createdAt"`
	UpdatedAt                string                  `json:"updatedAt"`
	ProcessedAt              *string                 `json:"processedAt"`
	Tags                     []string                `json:"tags"`
	DisplayFinancialStatus   string                  `json:"displayFinancialStatus"`
	DisplayFulfillmentStatus string                  `json:"displayFulfillmentStatus"`
	CurrentShippingPriceSet  MoneyBag                `json:"currentShippingPriceSet"`
	CurrentTotalTaxSet       MoneyBag                `json:"currentTotalTaxSet"`
	CurrentTotalPriceSet     MoneyBag                `json:"currentTotalPriceSet"`
	TotalRefundedSet         MoneyBag                `json:"totalRefundedSet"`
	TotalRefundedShippingSet MoneyBag                `json:"totalRefundedShippingSet"`
	CartDiscountAmountSet    *MoneyBag               `json:"cartDiscountAmountSet"`
	LineItems                LineItemConnection      `json:"lineItems"`
	CustomerJourneySummary   *CustomerJourneySummary `json:"customerJourneySummary"`
}

// LineItemConnection mirrors Shopify's connection/edges/node pagination
// shape for an order's line items.
type LineItemConnection struct {
	Edges []struct {
		Node LineItem `json:"node"`
	} `json:"edges"`
	PageInfo PageInfo `json:"pageInfo"`
}

// PageInfo is a connection's pagination state.
type PageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// Lines returns the order's line items unwrapped from the connection shape.
func (o Order) Lines() []LineItem {
	lines := make([]LineItem, len(o.LineItems.Edges))
	for i, e := range o.LineItems.Edges {
		lines[i] = e.Node
	}
	return lines
}
