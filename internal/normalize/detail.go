package normalize

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/hegarty/shop_platform/money"

	"github.com/hegarty/shop_ingestor/internal/shopify"
)

// Detail is what the ingestor stores beyond shop_platform's canonical
// OrderAttributes: each line tied to the variant and SKU sold, and the
// order's last-visit attribution. It stays inside the ingestor (written to
// order_line_items and orders); consumers such as shop_product_portfolio
// read those tables (its ADR 0011).
type Detail struct {
	Lines       []Line
	Attribution Attribution
}

// Line is one order line.
type Line struct {
	ShopifyLineItemID string
	Title             string
	VariantID         *string // nil when the variant has since been deleted
	ProductID         *string
	SKU               *string // as sold
	VariantTitle      *string
	Quantity          int // ordered, including refunded and removed units
	CurrentQuantity   int // excluding refunded and removed units
	UnitPrice         money.Amount
	OriginalTotal     money.Amount // before discounts, all units ordered
	Discounts         money.Amount // every discount allocated to the line, order-level included
	NetSales          money.Amount // after all discounts, refunded/removed units excluded, before tax
}

// LineDetail derives the stored line rows and the attribution of an order.
func LineDetail(o shopify.Order) (Detail, error) {
	var d Detail
	amount := func(line, field string, b shopify.MoneyBag) (money.Amount, error) {
		a, err := money.FromDecimalString(b.ShopMoney.Amount)
		if err != nil {
			return 0, fmt.Errorf("normalize: line item %s %s: %w", line, field, err)
		}
		return a, nil
	}
	for _, li := range o.Lines() {
		l := Line{
			ShopifyLineItemID: li.ID, Title: li.Title, SKU: nonEmpty(li.SKU), VariantTitle: nonEmpty(li.VariantTitle),
			Quantity: li.Quantity, CurrentQuantity: li.CurrentQuantity,
		}
		if li.Variant != nil {
			l.VariantID = &li.Variant.ID
		}
		if li.Product != nil {
			l.ProductID = &li.Product.ID
		}
		var err error
		if l.UnitPrice, err = amount(li.ID, "originalUnitPriceSet", li.OriginalUnitPriceSet); err != nil {
			return d, err
		}
		if l.OriginalTotal, err = amount(li.ID, "originalTotalSet", li.OriginalTotalSet); err != nil {
			return d, err
		}
		if l.NetSales, err = amount(li.ID, "priceAfterAllDiscountsBeforeTaxesSet", li.PriceAfterAllDiscountsBeforeTaxesSet); err != nil {
			return d, err
		}
		for _, da := range li.DiscountAllocations {
			a, err := amount(li.ID, "discountAllocations", da.AllocatedAmountSet)
			if err != nil {
				return d, err
			}
			l.Discounts = l.Discounts.Add(a)
		}
		d.Lines = append(d.Lines, l)
	}
	var err error
	d.Attribution, err = Attribute(o.CustomerJourneySummary)
	return d, err
}

func nonEmpty(s *string) *string {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	v := strings.TrimSpace(*s)
	return &v
}

// Attribution channels (last visit). Paid and organic are kept apart for
// search and social, so "search", "organic", "CPC" and "social" are all
// roll-ups of these.
const (
	ChannelPaidSearch    = "paid_search"
	ChannelPaidSocial    = "paid_social"
	ChannelPaidOther     = "paid_other"
	ChannelOrganicSearch = "organic_search"
	ChannelOrganicSocial = "organic_social"
	ChannelEmail         = "email"
	ChannelReferral      = "referral"
	ChannelDirect        = "direct"
	ChannelUnknown       = "unknown"
)

// CurrentAttributionVersion is bumped whenever the rules in Attribute
// change, so rows classified under older rules can be found and redone.
const CurrentAttributionVersion = 1

// Attribution is the order's last visit before purchase and its channel.
// Only the referrer's host and the landing page's path are kept: query
// strings can carry personal data and are not needed to classify.
type Attribution struct {
	Ready              bool // Shopify has finished attributing the sessions
	Source             *string
	SourceType         *string // Shopify MarketingTactic
	OccurredAt         *time.Time
	ReferrerHost       *string
	LandingPath        *string
	UTMSource          *string
	UTMMedium          *string
	UTMCampaign        *string
	UTMContent         *string
	UTMTerm            *string
	Channel            string
	AttributionVersion int
}

var (
	searchEngines  = []string{"google", "bing", "yahoo", "duckduckgo", "baidu", "yandex", "ecosia", "brave", "startpage"}
	socialNetworks = []string{"facebook", "instagram", "tiktok", "youtube", "twitter", "pinterest", "reddit", "snapchat", "linkedin", "threads", "fb", "ig", "x", "x.com", "t.co", "whatsapp", "messenger"}
	paidMediums    = []string{"cpc", "ppc", "paid", "paidsearch", "paid_search", "paid-search", "paidsocial", "paid_social", "paid-social", "cpm", "display", "ad", "ads", "paid_ads", "paid-ads", "sem"}
	emailTactics   = []string{"NEWSLETTER", "ABANDONED_CART", "MESSAGE", "NOTIFICATION", "TRANSACTIONAL", "LOYALTY"}
)

// matches reports whether a source or host names one of the services: the
// whole value, or one word of it split on dots, spaces, hyphens,
// underscores and slashes (www.google.com, l.facebook.com, "Google
// Shopping"). Twitter's short hosts are matched whole: t.co, x.com.
func matches(value string, services []string) bool {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return false
	}
	if in(v, services) {
		return true
	}
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(". -_/", r) }) {
		if len(part) > 1 && in(part, services) {
			return true
		}
	}
	return false
}

func in(v string, list []string) bool {
	for _, x := range list {
		if v == x {
			return true
		}
	}
	return false
}

// Attribute classifies the last visit (version 1 rules, in order):
//  1. no journey or no last visit: unknown;
//  2. paid (tactic AD or RETARGETING, or a paid UTM medium): social when
//     the source/referrer/medium is social, search when it is a search
//     engine or the medium is cpc/ppc/sem/search, otherwise paid_other;
//  3. email (an email-type tactic, or medium/source "email");
//  4. organic social (social source/referrer/medium, or tactic POST);
//  5. organic search (search-engine source/referrer, tactic SEO, or
//     medium "organic");
//  6. referral (tactic AFFILIATE or LINK, or any referrer);
//  7. direct (source "direct");
//  8. otherwise unknown.
func Attribute(j *shopify.CustomerJourneySummary) (Attribution, error) {
	a := Attribution{Channel: ChannelUnknown, AttributionVersion: CurrentAttributionVersion}
	if j == nil {
		return a, nil
	}
	a.Ready = j.Ready
	v := j.LastVisit
	if v == nil {
		return a, nil
	}
	a.Source = nonEmpty(&v.Source)
	a.SourceType = nonEmpty(v.SourceType)
	if v.OccurredAt != "" {
		t, err := time.Parse(time.RFC3339, v.OccurredAt)
		if err != nil {
			return a, fmt.Errorf("normalize: last visit occurredAt: %w", err)
		}
		a.OccurredAt = &t
	}
	if v.ReferrerURL != nil {
		if u, err := url.Parse(*v.ReferrerURL); err == nil && u.Hostname() != "" {
			h := strings.ToLower(u.Hostname())
			a.ReferrerHost = &h
		}
	}
	if v.LandingPage != nil {
		if u, err := url.Parse(*v.LandingPage); err == nil {
			p := u.EscapedPath()
			if p == "" {
				p = "/"
			}
			a.LandingPath = &p
		}
	}
	if u := v.UTMParameters; u != nil {
		a.UTMSource, a.UTMMedium, a.UTMCampaign, a.UTMContent, a.UTMTerm = nonEmpty(u.Source), nonEmpty(u.Medium), nonEmpty(u.Campaign), nonEmpty(u.Content), nonEmpty(u.Term)
	}

	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	tactic := strings.ToUpper(str(a.SourceType))
	medium := strings.ToLower(str(a.UTMMedium))
	sources := []string{str(a.UTMSource), str(a.Source), str(a.ReferrerHost)}
	named := func(services []string) bool {
		for _, s := range sources {
			if matches(s, services) {
				return true
			}
		}
		return false
	}
	social := named(socialNetworks) || strings.Contains(medium, "social")
	search := named(searchEngines)

	switch {
	case tactic == "AD" || tactic == "RETARGETING" || in(medium, paidMediums):
		switch {
		case social:
			a.Channel = ChannelPaidSocial
		case search || in(medium, []string{"cpc", "ppc", "sem", "paidsearch", "paid_search", "paid-search"}):
			a.Channel = ChannelPaidSearch
		default:
			a.Channel = ChannelPaidOther
		}
	case in(tactic, emailTactics) || medium == "email" || strings.EqualFold(str(a.Source), "email") || strings.EqualFold(str(a.UTMSource), "email"):
		a.Channel = ChannelEmail
	case social || tactic == "POST":
		a.Channel = ChannelOrganicSocial
	case search || tactic == "SEO" || medium == "organic":
		a.Channel = ChannelOrganicSearch
	case tactic == "AFFILIATE" || tactic == "LINK" || a.ReferrerHost != nil:
		a.Channel = ChannelReferral
	case strings.EqualFold(str(a.Source), "direct"):
		a.Channel = ChannelDirect
	}
	return a, nil
}
