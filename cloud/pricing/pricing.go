// Package pricing reads what cloud services cost by the providers' public price lists.
// They are list prices, without taxes, discounts or what a free tier leaves out.
package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	commonshttp "github.com/flanksource/commons/http"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	retryAttempts = 3
	retryDelay    = 500 * time.Millisecond
	// The longest list that this is for, of S3 in one region, has less than 1 MB.
	maxList = 32 << 20
)

// ErrNoPrice is for a price that a list does not have. It never means free.
var ErrNoPrice = errors.New("the price list does not have it")

// Tier is the price of each unit above a quantity in a month.
type Tier struct {
	Above float64 `json:"above"`
	// Dollars are those of one unit.
	Dollars float64 `json:"dollars"`
}

// Price is a list price in US dollars.
type Price struct {
	// Unit is one of what is counted, such as a request, a GB for a month or a key for one.
	Unit string `json:"unit"`
	// Tiers begin with the one above 0.
	Tiers []Tier `json:"tiers"`
	// Of is when the provider published the price, or when it was read if they do not
	// say.
	Of time.Time `json:"of"`
	// Source is the address of the list, for a person.
	Source string `json:"source"`
}

// Cost is what a quantity costs in a month.
func (p *Price) Cost(quantity float64) float64 {
	total := 0.0
	for i, tier := range p.Tiers {
		upTo := quantity
		if i+1 < len(p.Tiers) {
			upTo = min(quantity, p.Tiers[i+1].Above)
		}
		total += max(0, upTo-tier.Above) * tier.Dollars
	}
	return total
}

// check finds tiers that would give a wrong total, and puts them in order.
func (p *Price) check() error {
	slices.SortFunc(p.Tiers, func(a, b Tier) int {
		switch {
		case a.Above < b.Above:
			return -1
		case a.Above > b.Above:
			return 1
		}
		return 0
	})
	if len(p.Tiers) == 0 {
		return ErrNoPrice
	}
	if p.Tiers[0].Above != 0 {
		return fmt.Errorf("the prices begin above %g, and not at 0", p.Tiers[0].Above)
	}
	for i, tier := range p.Tiers {
		if i > 0 && tier.Above == p.Tiers[i-1].Above {
			return fmt.Errorf("two prices begin above %g", tier.Above)
		}
	}
	return nil
}

// Options configures a reader of price lists.
type Options struct {
	// Endpoint overrides the provider's address.
	Endpoint string
}

type list struct {
	client *commonshttp.Client
	base   string
	// read has each list once, since a command looks up several prices in it.
	lock sync.Mutex
	read map[string][]byte
}

func newList(options Options, address string) (*list, error) {
	if options.Endpoint != "" {
		address = options.Endpoint
	}
	if !endpoint.SecureRoot(address) {
		return nil, fmt.Errorf("pricing: invalid endpoint %q: want an https URL", endpoint.Redact(address))
	}
	client := commonshttp.NewClient().RetryStrategy(commonshttp.RetryOnStatus(retryAttempts, retryDelay, 429, 500, 502, 503, 504))
	return &list{client: client, base: strings.TrimRight(address, "/"), read: map[string][]byte{}}, nil
}

func (l *list) get(ctx context.Context, path string, query url.Values, into any) error {
	address := l.base + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	l.lock.Lock()
	defer l.lock.Unlock()
	data, ok := l.read[address]
	if !ok {
		response, err := l.client.R(ctx).Get(address)
		if err != nil {
			return endpoint.CleanError(err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode == http.StatusNotFound {
			return fmt.Errorf("there is no price list at %s: %w", l.base+path, ErrNoPrice)
		}
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("the price list at %s answered %s", l.base+path, response.Status)
		}
		if data, err = io.ReadAll(io.LimitReader(response.Body, maxList+1)); err != nil {
			return endpoint.CleanError(err)
		}
		if len(data) > maxList {
			return fmt.Errorf("the price list at %s has more than %d MB", l.base+path, maxList>>20)
		}
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("the price list at %s: %w", l.base+path, err)
	}
	l.read[address] = data
	return nil
}
