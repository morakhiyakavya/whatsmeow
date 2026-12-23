package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

type applicationForecasts struct {
	Retail      *string `json:"RETAIL"`
	SHNI        *string `json:"SHNI"`
	BHNI        *string `json:"BHNI"`
	Shareholder *string `json:"SHAREHOLDER"`
}

type assumptionInput struct {
	ShareholderLots *int64                      `json:"shareholder_lots"`
	ExpectedVersion *int                        `json:"expected_version"`
	GMP             *string                     `json:"gmp"`
	Factor          *string                     `json:"subject2_pricing_factor"`
	Applications    *applicationForecasts       `json:"expected_applications"`
	Reason          string                      `json:"change_reason"`
	Basis           map[string]calculationBasis `json:"calculation_basis"`
	AdditionalCost  *string                     `json:"additional_cost"`
	Shareholder     *shareholderForecast        `json:"shareholder_forecast"`
	BidForecasts    bidForecasts                `json:"bid_forecasts"`
}

type calculationBasis struct {
	Shares   string `json:"shares_per_application"`
	Capacity string `json:"capacity"`
	Unit     string `json:"unit"`
}

func (basis mapCalculationBasis) normalize() error {
	for code, value := range basis {
		if code != "RETAIL" && code != "RETAIL_199" && code != "SHNI" && code != "BHNI" && code != "SHAREHOLDER" {
			return errors.New("unknown calculation category")
		}
		shares, ok := decimal(value.Shares, false)
		if !ok || shares == "0" || !applicationCountPattern.MatchString(value.Capacity) || strings.TrimLeft(value.Capacity, "0") == "" ||
			value.Unit != "applications" && (value.Unit != "bid_amount_crore" || code != "SHAREHOLDER") {
			return errors.New("supply positive shares, a positive integer capacity, and matching forecast units")
		}
		value.Shares = shares
		value.Capacity = strings.TrimLeft(value.Capacity, "0")
		basis[code] = value
	}
	return nil
}

type mapCalculationBasis map[string]calculationBasis

var applicationCountPattern = regexp.MustCompile(`^[0-9]{1,24}$`)

func (in *assumptionInput) normalize() error {
	if err := in.BidForecasts.normalize(); err != nil {
		return err
	}
	if err := in.Shareholder.normalize(); err != nil {
		return err
	}
	if err := mapCalculationBasis(in.Basis).normalize(); err != nil {
		return err
	}
	if in.AdditionalCost != nil {
		value, ok := decimal(*in.AdditionalCost, true)
		_, fraction, _ := strings.Cut(value, ".")
		if !ok || len(fraction) > 2 {
			return errors.New("additional_cost must be a signed decimal with at most two fractional digits")
		}
		in.AdditionalCost = &value
	}
	if in.ExpectedVersion == nil || *in.ExpectedVersion < 0 || *in.ExpectedVersion >= 2147483647 {
		return errors.New("supply expected_version between 0 and 2147483646")
	}
	if in.GMP != nil {
		value, ok := decimal(*in.GMP, true)
		if !ok {
			return errors.New("GMP must be a signed decimal string with at most six fractional digits")
		}
		in.GMP = &value
	}
	if in.Factor == nil {
		return errors.New("supply subject2_pricing_factor as a decimal string between 0 and 1")
	}
	value, ok := decimal(*in.Factor, true)
	if !ok {
		return errors.New("subject 2 pricing factor must have at most six fractional digits")
	}
	factor, _ := new(big.Rat).SetString(value)
	if factor.Sign() < 0 || factor.Cmp(big.NewRat(1, 1)) > 0 {
		return errors.New("subject 2 pricing factor must be between 0 and 1")
	}
	in.Factor = &value
	if in.Applications == nil {
		return errors.New("supply expected_applications; unknown category counts may be null")
	}
	for _, count := range []*string{in.Applications.Retail, in.Applications.SHNI, in.Applications.BHNI, in.Applications.Shareholder} {
		if count == nil {
			continue
		}
		if !applicationCountPattern.MatchString(*count) {
			return errors.New("expected application counts must be positive integer strings of at most 24 digits")
		}
		normal := strings.TrimLeft(*count, "0")
		if normal == "" {
			return errors.New("use null for unknown application counts, not zero")
		}
		*count = normal
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if !validText(in.Reason, 2048) {
		return errors.New("supply a nonempty change_reason of at most 2048 bytes")
	}
	return nil
}

const assumptionJSON = `jsonb_build_object('business_id',v.business_id,'ipo_id',v.ipo_id,
 'version',v.version,'gmp',v.gmp::text,'subject2_pricing_factor',v.subject2_pricing_factor::text,
 'expected_applications',jsonb_build_object('RETAIL',trunc(v.retail_expected_applications)::text,
 'SHNI',trunc(v.shni_expected_applications)::text,'BHNI',trunc(v.bhni_expected_applications)::text,
 'SHAREHOLDER',trunc(v.shareholder_expected_applications)::text),'recorded_at',v.recorded_at,
 'changed_by_user_id',v.changed_by_user_id,'change_reason',v.change_reason,'calculation_basis',v.calculation_basis,'additional_cost',v.additional_cost::text,
 'bid_forecasts',v.bid_forecasts,'shareholder_lots',v.shareholder_lots,
 'shareholder_forecast',CASE WHEN v.shareholder_expected_bid_shares IS NOT NULL THEN
 jsonb_build_object('expected_bid_shares',v.shareholder_expected_bid_shares::text,'shares_per_bid',v.shareholder_shares_per_bid::text) END)`

func analyticsIPO(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("ipoID")
	if !validUUID(id) {
		fail(w, 400, "invalid_ipo", "Supply a valid IPO ID")
		return "", false
	}
	return strings.ToLower(id), true
}

func (a *api) getAnalyticsAssumptions(w http.ResponseWriter, r *http.Request, user actor) {
	id, ok := analyticsIPO(w, r)
	if !ok {
		return
	}
	var data, snapshot json.RawMessage
	var board, price, shareholderQuota string
	var lot, limit int64
	err := a.db.QueryRowContext(r.Context(), `SELECT coalesce((SELECT `+assumptionJSON+`
 FROM ipo_pos.ipo_dashboard_assumption_versions v WHERE business_id=$1 AND ipo_id=i.id
 ORDER BY version DESC LIMIT 1),jsonb_build_object('business_id',$1::uuid,'ipo_id',i.id,
 'version',0,'gmp',null,'subject2_pricing_factor','0.8','expected_applications',
 jsonb_build_object('RETAIL',null,'SHNI',null,'BHNI',null,'SHAREHOLDER',null),
 'recorded_at',null,'changed_by_user_id',null,'change_reason',null,'calculation_basis','{}'::jsonb,'additional_cost','0.00',
 'shareholder_forecast',null,'bid_forecasts','{}'::jsonb)) || jsonb_build_object(
 'source_basis',to_jsonb(b),'catalogue_last_seen_at',i.last_seen_at,'issue_size_shares',i.issue_size_shares::text),
 COALESCE(`+matchingForecastSnapshot+`,'{}'::jsonb),COALESCE(i.board,''),COALESCE(i.price_high::text,''),COALESCE(i.lot_size,0),
 COALESCE(`+shareholderQuotaSQL+`,''),`+shareholderLimitSQL+`
 FROM ipo_pos.ipos i LEFT JOIN LATERAL (SELECT * FROM ipo_pos.ipo_dashboard_basis_versions
 WHERE ipo_id=i.id ORDER BY version DESC LIMIT 1) b ON true WHERE i.id=$2`, user.BusinessID, id).Scan(&data, &snapshot, &board, &price, &lot, &shareholderQuota, &limit)
	if err != nil {
		dbFailure(w, err)
		return
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(data, &result); err != nil {
		dbFailure(w, err)
		return
	}
	capacities := map[string]string{}
	pools := catalogueAllotmentPools(snapshot)
	for code, pool := range pools {
		if capacity := pool.basis().Capacity; capacity != "0" && code != "RETAIL_199" {
			capacities[code] = capacity
		}
	}
	result["estimated_application_capacity"], _ = json.Marshal(capacities)
	delete(pools, "RETAIL_199")
	result["allotment_pool_terms"], _ = json.Marshal(pools)
	if bid := maximumRetailBid(board, price, lot); bid != nil {
		result["retail_199_bid"], _ = json.Marshal(bid)
	}
	result["shareholder_reserved_shares"], _ = json.Marshal(shareholderQuota)
	var forecast *shareholderForecast
	if err := json.Unmarshal(result["shareholder_forecast"], &forecast); err != nil {
		dbFailure(w, err)
		return
	}
	var lots *int64
	if value := result["shareholder_lots"]; value != nil {
		if err := json.Unmarshal(value, &lots); err != nil {
			dbFailure(w, err)
			return
		}
	}
	if estimate, _ := forecast.forLots(lots, lot, limit).estimate(shareholderQuota); estimate != nil {
		result["shareholder_expected_shares_per_bid"], _ = json.Marshal(positionString(estimate, 6))
	}
	writeJSON(w, 200, result)
}

func (a *api) putAnalyticsAssumptions(w http.ResponseWriter, r *http.Request, user actor) {
	id, ok := analyticsIPO(w, r)
	if !ok {
		return
	}
	studio := r.URL.Query().Get("studio") == "1"
	var input assumptionInput
	if !decode(w, r, &input) {
		return
	}
	if input.ShareholderLots != nil && (*input.ShareholderLots <= 0 || input.Shareholder == nil || !studio && input.Shareholder.SharesPerBid == "") {
		fail(w, 400, "invalid_assumptions", "Supply positive shareholder lots with the forecast")
		return
	}
	if err := input.normalize(); err != nil {
		fail(w, 400, "invalid_assumptions", err.Error())
		return
	}
	var data json.RawMessage
	var basis, bidInputs any
	if input.Basis != nil {
		encoded, _ := json.Marshal(input.Basis)
		basis = string(encoded)
	}
	if input.BidForecasts != nil {
		encoded, _ := json.Marshal(input.BidForecasts)
		bidInputs = string(encoded)
	}
	var expectedBidShares, sharesPerBid *string
	if input.Shareholder != nil && input.Shareholder.ExpectedBidShares != "" {
		if studio && input.ShareholderLots == nil {
			fail(w, 400, "invalid_shareholder_lots", "Supply the selected number of lots with the forecast")
			return
		}
		expectedBidShares, sharesPerBid = &input.Shareholder.ExpectedBidShares, &input.Shareholder.SharesPerBid
	}
	err := a.db.QueryRowContext(r.Context(), `INSERT INTO ipo_pos.ipo_dashboard_assumption_versions AS v
 (business_id,ipo_id,version,gmp,subject2_pricing_factor,retail_expected_applications,
 shni_expected_applications,bhni_expected_applications,shareholder_expected_applications,
 changed_by_user_id,change_reason,calculation_basis,additional_cost,shareholder_expected_bid_shares,shareholder_shares_per_bid,bid_forecasts,shareholder_lots)
 SELECT $1,i.id,$3,$4,$5,$6,$7,$8,$9,$10,$11,
 COALESCE($12::jsonb,previous.calculation_basis,'{}'::jsonb),
 COALESCE($13::numeric,previous.additional_cost,0),
 CASE WHEN $14::boolean THEN $15::numeric ELSE previous.shareholder_expected_bid_shares END,
 CASE WHEN $14::boolean THEN $16::numeric ELSE previous.shareholder_shares_per_bid END,
 COALESCE($17::jsonb,previous.bid_forecasts,'{}'::jsonb),
 CASE WHEN $14::boolean THEN $18::bigint ELSE previous.shareholder_lots END
 FROM ipo_pos.ipos i LEFT JOIN LATERAL (SELECT version,gmp,subject2_pricing_factor,shareholder_lots,calculation_basis,additional_cost,shareholder_expected_bid_shares,shareholder_shares_per_bid,bid_forecasts
 FROM ipo_pos.ipo_dashboard_assumption_versions WHERE business_id=$1 AND ipo_id=i.id ORDER BY version DESC LIMIT 1) previous ON true
 WHERE i.id=$2 AND (($15::numeric IS NULL AND $18::bigint IS NULL) OR `+shareholderQuotaSQL+` IS NOT NULL)
 AND ($18::bigint IS NULL OR (i.lot_size>0 AND $18 BETWEEN 1 AND `+shareholderLimitSQL+`
 AND ($16::numeric IS NULL OR $18::numeric*i.lot_size=$16::numeric)))
 -- Studio edits GMP and margin percent to hundredths. Preserve unchanged legacy precision.
 AND (NOT $19::boolean OR COALESCE(previous.version,0)<>$3::integer-1 OR (
   ($4::numeric IS NULL OR $4::numeric=round($4::numeric,2) OR $4::numeric=previous.gmp)
   AND ($5::numeric=round($5::numeric,4) OR $5::numeric=previous.subject2_pricing_factor)))
 RETURNING `+assumptionJSON, user.BusinessID, id, *input.ExpectedVersion+1, input.GMP,
		input.Factor, input.Applications.Retail, input.Applications.SHNI, input.Applications.BHNI, input.Applications.Shareholder, user.UserID,
		input.Reason, basis, input.AdditionalCost, input.Shareholder != nil, expectedBidShares, sharesPerBid, bidInputs, input.ShareholderLots, studio).Scan(&data)
	if err != nil {
		if studio && errors.Is(err, sql.ErrNoRows) && (input.GMP != nil && fractionalDigits(*input.GMP) > 2 || fractionalDigits(*input.Factor) > 4) {
			fail(w, 400, "invalid_assumptions", "Use up to two decimal places for GMP and margin percent and check the latest lot terms")
			return
		}
		if input.ShareholderLots != nil && errors.Is(err, sql.ErrNoRows) {
			fail(w, 400, "invalid_shareholder_lots", "Check the current lot size, reservation and bid limit")
			return
		}
		if expectedBidShares != nil && errors.Is(err, sql.ErrNoRows) {
			fail(w, 400, "shareholder_quota_missing", "A published shareholder share quota is needed to save this forecast")
			return
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40001" {
			fail(w, 409, "version_conflict", "Assumptions changed; fetch the current version before retrying")
			return
		}
		dbFailure(w, err)
		return
	}
	if studio {
		writeJSON(w, 200, a.studioAfterInputs(r, user, id, data))
		return
	}
	writeJSON(w, 200, data)
}

func fractionalDigits(s string) int {
	_, fraction, _ := strings.Cut(s, ".")
	return len(fraction)
}

func (a *api) analyticsAssumptionHistory(w http.ResponseWriter, r *http.Request, user actor) {
	id, ok := analyticsIPO(w, r)
	if !ok {
		return
	}
	p, ok := readPage(w, r)
	if !ok {
		return
	}
	if p.After != nil {
		fail(w, 400, "invalid_page", "History uses before_version, not cursor")
		return
	}
	var before any
	if text := r.URL.Query().Get("before_version"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 2147483647 {
			fail(w, 400, "invalid_page", "Invalid before_version")
			return
		}
		before = n
	}
	var exists bool
	if err := a.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM ipo_pos.ipos WHERE id=$1)`, id).Scan(&exists); err != nil {
		dbFailure(w, err)
		return
	}
	if !exists {
		fail(w, 404, "not_found", "IPO not found")
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT `+assumptionJSON+` FROM ipo_pos.ipo_dashboard_assumption_versions v
 WHERE business_id=$1 AND ipo_id=$2 AND ($3::integer IS NULL OR version<$3)
 ORDER BY version DESC LIMIT $4`, user.BusinessID, id, before, p.Limit+1)
	if err != nil {
		dbFailure(w, err)
		return
	}
	defer rows.Close()
	items := []json.RawMessage{}
	var next *int
	last := 0
	for rows.Next() {
		var data json.RawMessage
		if err = rows.Scan(&data); err != nil {
			dbFailure(w, err)
			return
		}
		if len(items) == p.Limit {
			next = &last
			break
		}
		var entry struct{ Version int }
		if err = json.Unmarshal(data, &entry); err != nil {
			dbFailure(w, err)
			return
		}
		last = entry.Version
		items = append(items, data)
	}
	if err = rows.Err(); err != nil {
		dbFailure(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_before_version": next})
}
