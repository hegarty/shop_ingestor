package normalize

import (
	"testing"

	"github.com/hegarty/shop_ingestor/internal/shopify"
)

func ptr(s string) *string { return &s }

// TestLineDetail_TiesEachLineToVariantSKUAndNetSales: every line keeps the
// variant, product and SKU sold, units ordered and kept, the unit price,
// every discount allocated to it (order-level included) and its net sales;
// a deleted variant and a blank SKU are stored as unknown, not guessed.
func TestLineDetail_TiesEachLineToVariantSKUAndNetSales(t *testing.T) {
	o := shopify.Order{ID: "gid://shopify/Order/9"}
	o.LineItems.Edges = []struct {
		Node shopify.LineItem `json:"node"`
	}{
		{Node: shopify.LineItem{
			ID: "gid://shopify/LineItem/1", Title: "Foot Pegs", Quantity: 3, CurrentQuantity: 2,
			Variant: &shopify.Ref{ID: "gid://shopify/ProductVariant/2002"}, Product: &shopify.Ref{ID: "gid://shopify/Product/1002"},
			SKU: ptr(" PEG-UB-BK "), VariantTitle: ptr("Black"),
			OriginalUnitPriceSet: moneyBag("89.00"), OriginalTotalSet: moneyBag("267.00"),
			DiscountAllocations:                  []shopify.DiscountAllocation{{AllocatedAmountSet: moneyBag("10.00")}, {AllocatedAmountSet: moneyBag("5.50")}},
			PriceAfterAllDiscountsBeforeTaxesSet: moneyBag("167.67"),
		}},
		{Node: shopify.LineItem{
			ID: "gid://shopify/LineItem/2", Title: "Old sample", Quantity: 1, CurrentQuantity: 1, SKU: ptr(""),
			OriginalUnitPriceSet: moneyBag("5.00"), OriginalTotalSet: moneyBag("5.00"), PriceAfterAllDiscountsBeforeTaxesSet: moneyBag("5.00"),
		}},
	}
	d, err := LineDetail(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Lines) != 2 {
		t.Fatalf("got %d lines", len(d.Lines))
	}
	l := d.Lines[0]
	if *l.VariantID != "gid://shopify/ProductVariant/2002" || *l.ProductID != "gid://shopify/Product/1002" || *l.SKU != "PEG-UB-BK" || *l.VariantTitle != "Black" {
		t.Errorf("identity: %+v", l)
	}
	if l.Quantity != 3 || l.CurrentQuantity != 2 || l.UnitPrice.DecimalString() != "89.00" || l.OriginalTotal.DecimalString() != "267.00" ||
		l.Discounts.DecimalString() != "15.50" || l.NetSales.DecimalString() != "167.67" {
		t.Errorf("amounts: qty %d/%d unit %s total %s disc %s net %s", l.Quantity, l.CurrentQuantity, l.UnitPrice.DecimalString(),
			l.OriginalTotal.DecimalString(), l.Discounts.DecimalString(), l.NetSales.DecimalString())
	}
	if l2 := d.Lines[1]; l2.VariantID != nil || l2.ProductID != nil || l2.SKU != nil || l2.Discounts != 0 {
		t.Errorf("deleted variant / blank SKU should be nil: %+v", l2)
	}
	if d.Attribution.Channel != ChannelUnknown || d.Attribution.Ready {
		t.Errorf("no journey should be unknown and not ready: %+v", d.Attribution)
	}

	o.LineItems.Edges[0].Node.PriceAfterAllDiscountsBeforeTaxesSet = moneyBag("abc")
	if _, err := LineDetail(o); err == nil {
		t.Error("a malformed amount should fail, not store zero")
	}
}

// TestAttribute_LastVisitChannels covers the version 1 rules in order.
func TestAttribute_LastVisitChannels(t *testing.T) {
	visit := func(source, tactic, medium, utmSource, referrer string) *shopify.CustomerJourneySummary {
		v := &shopify.CustomerVisit{Source: source, OccurredAt: "2026-12-01T10:00:00Z", LandingPage: ptr("https://shop.example/products/pegs?email=a@b.c")}
		if tactic != "" {
			v.SourceType = ptr(tactic)
		}
		if referrer != "" {
			v.ReferrerURL = ptr(referrer)
		}
		if medium != "" || utmSource != "" {
			v.UTMParameters = &shopify.UTMParameters{Medium: ptr(medium), Source: ptr(utmSource)}
		}
		return &shopify.CustomerJourneySummary{Ready: true, LastVisit: v}
	}
	cases := []struct {
		name string
		j    *shopify.CustomerJourneySummary
		want string
	}{
		{"no journey", nil, ChannelUnknown},
		{"journey without a visit", &shopify.CustomerJourneySummary{Ready: true}, ChannelUnknown},
		{"google ads", visit("google", "AD", "cpc", "google", "https://www.google.com/"), ChannelPaidSearch},
		{"cpc with no named source", visit("unknown", "", "cpc", "", ""), ChannelPaidSearch},
		{"meta ads", visit("facebook", "AD", "paid", "facebook", "https://l.facebook.com/"), ChannelPaidSocial},
		{"instagram paid_social medium", visit("instagram", "", "paid_social", "ig", ""), ChannelPaidSocial},
		{"retargeting elsewhere", visit("criteo", "RETARGETING", "", "", ""), ChannelPaidOther},
		{"newsletter", visit("email", "NEWSLETTER", "", "", ""), ChannelEmail},
		{"utm email", visit("klaviyo", "", "email", "klaviyo", ""), ChannelEmail},
		{"organic instagram", visit("instagram", "", "", "", "https://l.instagram.com/"), ChannelOrganicSocial},
		{"organic post", visit("someforum", "POST", "", "", ""), ChannelOrganicSocial},
		{"t.co referrer", visit("t.co", "", "", "", "https://t.co/abc"), ChannelOrganicSocial},
		{"organic google", visit("google", "SEO", "", "", "https://www.google.com/"), ChannelOrganicSearch},
		{"bing referrer only", visit("bing.com", "", "", "", "https://www.bing.com/search?q=pegs"), ChannelOrganicSearch},
		{"blog link", visit("electricbikeblog.example", "LINK", "", "", "https://electricbikeblog.example/review"), ChannelReferral},
		{"direct", visit("direct", "", "", "", ""), ChannelDirect},
		{"bigcommerce is not ig", visit("bigshop", "", "", "", ""), ChannelUnknown},
	}
	for _, c := range cases {
		a, err := Attribute(c.j)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if a.Channel != c.want || a.AttributionVersion != CurrentAttributionVersion {
			t.Errorf("%s: channel %q (v%d), want %q", c.name, a.Channel, a.AttributionVersion, c.want)
		}
	}

	a, _ := Attribute(visit("bing.com", "", "", "", "https://www.bing.com/search?q=pegs"))
	if *a.ReferrerHost != "www.bing.com" || *a.LandingPath != "/products/pegs" || !a.Ready || a.OccurredAt == nil {
		t.Errorf("only the referrer host and the landing path are kept: %+v", a)
	}
	if _, err := Attribute(&shopify.CustomerJourneySummary{LastVisit: &shopify.CustomerVisit{OccurredAt: "yesterday"}}); err == nil {
		t.Error("a malformed visit time should fail")
	}
}
