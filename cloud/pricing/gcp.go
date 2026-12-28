package pricing

import (
	"fmt"
	"time"
)

// gcpKMSPage is where a person can check the prices below. Google's catalog needs a
// login, so a release has them as they were on gcpKMSOf.
const gcpKMSPage = "https://cloud.google.com/kms/pricing"

var gcpKMSOf = time.Date(2026, time.December, 28, 0, 0, 0, 0, time.UTC)

// hoursPerMonth is what Google bills a month as.
const hoursPerMonth = 730

// GCPKMS is something that Google Cloud KMS charges for. Its prices are the same in
// every region.
type GCPKMS string

const (
	// GCPSoftwareKey is an active version of a key that is not in an HSM.
	GCPSoftwareKey GCPKMS = "software key version"
	// GCPHSMKey is one in an HSM, for encryption or RSA of 2048 bits.
	GCPHSMKey GCPKMS = "HSM key version"
	// GCPHSMCurveKey is one in an HSM with an elliptic curve, or RSA of 3072 or 4096 bits.
	GCPHSMCurveKey GCPKMS = "HSM elliptic curve key version"
	// GCPOperation is a use of a key, but for those of GCPHSMCurveKey.
	GCPOperation GCPKMS = "key operation"
	// GCPHSMCurveOperation is a use of a GCPHSMCurveKey.
	GCPHSMCurveOperation GCPKMS = "HSM elliptic curve key operation"
)

var gcpKMSPrices = map[GCPKMS][]Tier{
	GCPSoftwareKey:       {{Dollars: 0.000082192 * hoursPerMonth}},
	GCPHSMKey:            {{Dollars: 0.001369863 * hoursPerMonth}},
	GCPHSMCurveKey:       {{Dollars: 0.003424658 * hoursPerMonth}, {Above: 2000, Dollars: 0.001369863 * hoursPerMonth}},
	GCPOperation:         {{Dollars: 0.03 / 10_000}},
	GCPHSMCurveOperation: {{Dollars: 0.15 / 10_000}},
}

// GCPKMSPrice is a price as this release knows it. Of says from when it is.
func GCPKMSPrice(item GCPKMS) (*Price, error) {
	tiers, ok := gcpKMSPrices[item]
	if !ok {
		return nil, fmt.Errorf("the price of %s in Google Cloud KMS: %w", item, ErrNoPrice)
	}
	return &Price{Unit: string(item), Tiers: append([]Tier(nil), tiers...), Of: gcpKMSOf, Source: gcpKMSPage}, nil
}
