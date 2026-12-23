package main

import "math/big"

// Prefer explicit issue terms. The mainboard planning default follows the
// existing retail bid ceiling. Never infer a limit for an unknown price or SME.
const shareholderLimitSQL = `(CASE
 WHEN i.metadata ? 'shareholder_max_lots' THEN CASE WHEN i.metadata->>'shareholder_max_lots' ~ '^[1-9][0-9]{0,8}$'
 THEN (i.metadata->>'shareholder_max_lots')::bigint ELSE 0 END
 WHEN i.board='Mainboard' AND i.price_high>0 AND i.lot_size>0
 THEN floor(200000/(i.price_high*i.lot_size))::bigint ELSE 0 END)`

type formGuidance struct {
	R1       *string `json:"r1"`
	R2       *string `json:"r2"`
	Expected *string `json:"expected"`
	Chance   *string `json:"probability,omitempty"`
	Allotted *string `json:"if_allotted,omitempty"`
}

func (p *livePosition) shareholderAllocation(expected *big.Rat) (*big.Rat, *big.Rat) {
	if p.LotSize <= 0 || p.ShareholderForecast == nil || expected == nil || p.ShareholderAvailability == "not_offered" {
		return nil, nil
	}
	bid, ok := new(big.Int).SetString(p.ShareholderForecast.SharesPerBid, 10)
	if !ok || bid.Sign() <= 0 || new(big.Int).Mod(bid, big.NewInt(p.LotSize)).Sign() != 0 {
		return nil, nil
	}
	lot := big.NewRat(p.LotSize, 1)
	if expected.Cmp(lot) < 0 {
		return lot, new(big.Rat).Quo(expected, lot)
	}
	return expected, big.NewRat(1, 1)
}

// Quote one form through the same pricing path even before the first trade.
func (p *livePosition) buildGuidance() error {
	var gmp *big.Rat
	if p.GMP != nil {
		value, err := positionNumber(*p.GMP)
		if err != nil {
			return err
		}
		gmp = value
	}
	p.Guidance = make(map[string]formGuidance)
	for _, code := range []string{"RETAIL", "SHAREHOLDER", "SHNI", "BHNI", "RETAIL_199"} {
		b := positionBucket{Form: code, Subject: "subject_1"}
		if err := forecastPositionBucket(p, &b, big.NewRat(1, 1), gmp); err != nil {
			return err
		}
		if b.ExpectedShares == nil {
			continue
		}
		row := formGuidance{R1: b.Subject1Rate, R2: b.Subject2Rate, Expected: b.ExpectedShares}
		if code == "SHAREHOLDER" {
			e, _ := p.ShareholderForecast.estimate(p.ShareholderReservedShares)
			if allotted, prob := p.shareholderAllocation(e); prob != nil {
				row.Chance = positionString(prob, 8)
				row.Allotted = positionString(allotted, 6)
			}
		}
		p.Guidance[code] = row
	}
	return nil
}
