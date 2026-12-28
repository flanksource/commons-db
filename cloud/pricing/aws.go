package pricing

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const awsLists = "https://pricing.us-east-1.amazonaws.com"

// awsName is part of the address of a list.
var awsName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// AWS reads the price lists of AWS, which need no account.
type AWS struct{ list *list }

// NewAWS makes a reader.
func NewAWS(options Options) (*AWS, error) {
	l, err := newList(options, awsLists)
	return &AWS{l}, err
}

// AWSItem is something that AWS charges for in one region.
type AWSItem struct {
	// Service is the code of its list, such as awskms or AmazonS3.
	Service string
	Region  string
	// Usage is the usage type without the region in front of it, such as KMS-Keys or
	// TimedStorage-ByteHrs.
	Usage string
}

type awsList struct {
	PublicationDate time.Time `json:"publicationDate"`
	Products        map[string]struct {
		Attributes struct {
			UsageType string `json:"usagetype"`
		} `json:"attributes"`
	} `json:"products"`
	Terms struct {
		OnDemand map[string]map[string]struct {
			PriceDimensions map[string]struct {
				Unit         string            `json:"unit"`
				BeginRange   string            `json:"beginRange"`
				PricePerUnit map[string]string `json:"pricePerUnit"`
			} `json:"priceDimensions"`
		} `json:"OnDemand"`
	} `json:"terms"`
}

// Price looks one up.
func (a *AWS) Price(ctx context.Context, item AWSItem) (_ *Price, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("the price of %s %s in %s: %w", item.Service, item.Usage, item.Region, err)
		}
	}()
	if !awsName.MatchString(item.Service) || !awsName.MatchString(item.Region) || item.Usage == "" {
		return nil, fmt.Errorf("a service, a region and a usage type are required")
	}
	path := "/offers/v1.0/aws/" + item.Service + "/current/" + item.Region + "/index.json"
	var prices awsList
	if err := a.list.get(ctx, path, nil, &prices); err != nil {
		return nil, err
	}
	sku, err := prices.find(item)
	if err != nil {
		return nil, err
	}
	offers := prices.Terms.OnDemand[sku]
	if len(offers) != 1 {
		return nil, fmt.Errorf("it has %d offers, not 1", len(offers))
	}
	price := &Price{Of: prices.PublicationDate, Source: a.list.base + path}
	for _, offer := range offers {
		for _, dimension := range offer.PriceDimensions {
			text, ok := dimension.PricePerUnit["USD"]
			if !ok {
				return nil, fmt.Errorf("it is not in US dollars: %w", ErrNoPrice)
			}
			dollars, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return nil, err
			}
			above, err := strconv.ParseFloat(dimension.BeginRange, 64)
			if err != nil {
				return nil, err
			}
			price.Unit = dimension.Unit
			price.Tiers = append(price.Tiers, Tier{Above: above, Dollars: dollars})
		}
	}
	return price, price.check()
}

// find gives the product of a usage type. A list has it alone, as in us-east-1, after
// the region, or after a short name of the region such as EU. Alone comes first: in
// us-east-1, Tables-TimedStorage-ByteHrs is something else and not of a region Tables.
func (l *awsList) find(item AWSItem) (string, error) {
	var alone, ofRegion, short []string
	for sku, product := range l.Products {
		before, ok := strings.CutSuffix(product.Attributes.UsageType, item.Usage)
		switch before = strings.TrimSuffix(before, "-"); {
		case !ok || product.Attributes.UsageType != item.Usage && before+"-"+item.Usage != product.Attributes.UsageType:
		case before == "":
			alone = append(alone, sku)
		case before == item.Region:
			ofRegion = append(ofRegion, sku)
		case !strings.Contains(before, "-"):
			short = append(short, sku)
		}
	}
	for _, found := range [][]string{alone, ofRegion, short} {
		switch len(found) {
		case 0:
		case 1:
			return found[0], nil
		default:
			return "", fmt.Errorf("the price list has %d of them", len(found))
		}
	}
	return "", ErrNoPrice
}
