package pricing

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const azureList = "https://prices.azure.com"

// Azure reads the retail prices of Azure, which need no account.
type Azure struct{ list *list }

// NewAzure makes a reader.
func NewAzure(options Options) (*Azure, error) {
	l, err := newList(options, azureList)
	return &Azure{l}, err
}

// AzureItem is something that Azure charges for in one region. The names are those of
// the list, such as Key Vault, Key Vault, Premium and Operations.
type AzureItem struct {
	Region, Service, Product, SKU, Meter string
}

// Azure counts in units such as 10K, 1 GB/Month and 1 Rotation.
var azureUnit = regexp.MustCompile(`^(\d+)([KM]?)(?:\s*/\s*Month|\s+(.+))?$`)

// Price looks one up.
func (a *Azure) Price(ctx context.Context, item AzureItem) (_ *Price, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("the price of %s %s in %s: %w", item.SKU, item.Meter, item.Region, err)
		}
	}()
	filter := []string{"priceType eq 'Consumption'"}
	for _, field := range [][2]string{{"armRegionName", item.Region}, {"serviceName", item.Service}, {"productName", item.Product}, {"skuName", item.SKU}, {"meterName", item.Meter}} {
		if field[1] == "" {
			return nil, fmt.Errorf("a %s is required", field[0])
		}
		filter = append(filter, field[0]+" eq '"+strings.ReplaceAll(field[1], "'", "''")+"'")
	}
	var prices struct {
		Items []struct {
			CurrencyCode     string  `json:"currencyCode"`
			RetailPrice      float64 `json:"retailPrice"`
			TierMinimumUnits float64 `json:"tierMinimumUnits"`
			UnitOfMeasure    string  `json:"unitOfMeasure"`
		}
		NextPageLink string
	}
	query := url.Values{"$filter": {strings.Join(filter, " and ")}}
	if err := a.list.get(ctx, "/api/retail/prices", query, &prices); err != nil {
		return nil, err
	}
	if prices.NextPageLink != "" {
		return nil, fmt.Errorf("the price list has more than one page of them")
	}
	price := &Price{Of: time.Now(), Source: a.list.base + "/api/retail/prices?" + query.Encode()}
	for _, one := range prices.Items {
		if one.CurrencyCode != "USD" {
			return nil, fmt.Errorf("it is in %q and not in US dollars: %w", one.CurrencyCode, ErrNoPrice)
		}
		each, unit, err := readAzureUnit(one.UnitOfMeasure)
		if err != nil {
			return nil, err
		}
		if price.Unit != "" && price.Unit != unit {
			return nil, fmt.Errorf("the price list counts it as %s and as %s", price.Unit, unit)
		}
		price.Unit = unit
		price.Tiers = append(price.Tiers, Tier{Above: one.TierMinimumUnits * each, Dollars: one.RetailPrice / each})
	}
	return price, price.check()
}

// readAzureUnit gives how many a price is for, and of what.
func readAzureUnit(text string) (float64, string, error) {
	parts := azureUnit.FindStringSubmatch(text)
	if parts == nil {
		return 0, "", fmt.Errorf("the price is for %q, which is not a number of units", text)
	}
	each, err := strconv.ParseFloat(parts[1], 64)
	if err != nil || each == 0 {
		return 0, "", fmt.Errorf("the price is for %q, which is not a number of units", text)
	}
	each *= map[string]float64{"": 1, "K": 1e3, "M": 1e6}[parts[2]]
	unit := parts[3]
	if unit == "" {
		unit = "each"
	}
	return each, unit, nil
}
