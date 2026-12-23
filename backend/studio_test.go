package main

import (
	"math/big"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func checkStudioEdits(t *testing.T, client testClient, base, ipo, customer string, exec func(string, ...any)) {
	t.Helper()
	exec(`UPDATE ipo_pos.ipos SET lot_size=100,board='Mainboard',price_high=200,metadata='{"shareholder_max_lots":10}' WHERE id=$1`, ipo)
	exec(`INSERT INTO ipo_pos.ipo_reservations(ipo_id,category,reserved_shares,basis,source_url,observed_at)
           VALUES($1,'Shareholder',10000,'shares','https://example.test',now())`, ipo)
	exec(`INSERT INTO ipo_pos.ipo_subscriptions(ipo_id,category,label,source,coverage,offered_shares,applications,multiple,observed_at)
           VALUES($1,'retail','Retail','nse','NSE+BSE',12005,30,0.25,now())`, ipo)
	exec(`SELECT ipo_pos.capture_ipo_dashboard_basis($1)`, ipo)
	pathInputs := base + "/ipos/" + ipo + "/analytics-assumptions?studio=1"
	input := map[string]any{"expected_version": 1, "gmp": "50.001", "subject2_pricing_factor": "0.8012", "expected_applications": map[string]any{},
		"change_reason": "Select lots before demand", "shareholder_lots": 10, "shareholder_forecast": map[string]any{}}
	code, body, _ := client.request("PUT", pathInputs, input, "")
	expectStatus(t, 400, code, body)
	input["gmp"], input["subject2_pricing_factor"] = "50.00", "0.80123"
	code, body, _ = client.request("PUT", pathInputs, input, "")
	expectStatus(t, 400, code, body)
	input["subject2_pricing_factor"] = "0.8"
	code, body, _ = client.request("PUT", pathInputs, input, "")
	expectStatus(t, 200, code, body)
	pos := body["position"].(map[string]any)
	if pos["shareholder_lots"] != float64(10) || pos["shareholder_forecast"] != nil || pos["guidance"] != nil || len(pos["categories"].([]any)) != 0 {
		t.Fatal("lots alone produced a price", pos)
	}
	src := pos["source_details"].(map[string]any)["RETAIL"].(map[string]any)
	if src["reserved_shares"] != "12005" || src["applications"] != "30" || src["multiple"] != "0.250000" || src["coverage"] != "NSE+BSE" {
		t.Fatal("wrong catalogue figures", src)
	}
	input["expected_version"], input["shareholder_forecast"] = 2, shareholderForecast{"200000", "1000"}
	code, body, _ = client.request("PUT", pathInputs, input, "")
	expectStatus(t, 200, code, body)
	pos = body["position"].(map[string]any)
	quoteBefore := pos["guidance"].(map[string]any)["SHAREHOLDER"].(map[string]any)
	if quoteBefore["r1"] != "2500" || quoteBefore["r2"] != "4000" || quoteBefore["probability"] != "0.50000000" || pos["transaction_count"] != float64(0) {
		t.Fatal("wrong pre-trade guidance", pos)
	}
	at := time.Now().UTC().Format(time.RFC3339)
	for _, qty := range []string{"-2", "3"} {
		trade := map[string]string{"ipo_id": ipo, "customer_id": customer, "form_type_code": "SHAREHOLDER", "category": "subject_2",
			"occurred_at": at, "quantity": qty, "rate": "-12.25", "change_reason": "studio tests"}
		code, body, _ := client.request("POST", base+"/transactions", trade, "studio-test-"+qty)
		expectStatus(t, 201, code, body)
	}
	put := func(version, lots, want int) {
		data := map[string]any{"expected_version": version, "gmp": "50", "subject2_pricing_factor": "0.8", "expected_applications": map[string]any{},
			"change_reason": "Studio inputs", "shareholder_lots": lots, "shareholder_forecast": shareholderForecast{"200000", strconv.Itoa(lots * 100)}}
		code, body, _ := client.request("PUT", pathInputs, data, "")
		expectStatus(t, want, code, body)
		if want == 200 {
			home := body["home"].(map[string]any)
			pos := body["position"].(map[string]any)
			if home["revision"] != pos["revision"] || body["version"] != pos["assumption_version"] ||
				pos["shareholder_lots"] != float64(lots) || pos["transaction_count"] != float64(2) || pos["net_recorded_amount"] != "-12.25" {
				t.Fatal("inconsistent input snapshot", body)
			}
		}
	}
	put(3, 11, 400)
	put(3, 10, 200)
	put(3, 5, 409)
	put(4, 5, 200)
	code, report, _ := client.request("GET", base+"/dashboard/ipos/"+ipo+"?include=categories", nil, "")
	expectStatus(t, 200, code, report)
	quote := report["guidance"].(map[string]any)["SHAREHOLDER"].(map[string]any)
	if quote["expected"] != "25.000000" || quote["r2"] != "4000" || report["net_premium_cost"] != "-3.06" {
		t.Fatal(report)
	}
	code, home, _ := client.request("GET", base+"/studio", nil, "")
	expectStatus(t, 200, code, home)
	totals := home["desk"].(map[string]any)
	if totals["buy"] != "-36.75" || totals["sell"] != "-24.50" {
		t.Fatal(totals)
	}
	path := base + "/studio/history?today=1&limit=1&stamp=" + field(t, home, "stamp")
	code, first, _ := client.request("GET", path, nil, "")
	expectStatus(t, 200, code, first)
	code, second, _ := client.request("GET", path+"&cursor="+field(t, first, "next_cursor"), nil, "")
	expectStatus(t, 200, code, second)
	key := func(page map[string]any) string { return field(t, page["items"].([]any)[0].(map[string]any), "id") }
	if key(first) == key(second) || second["next_cursor"] != nil {
		t.Fatal("unstable cursor")
	}
	exec(`UPDATE ipo_pos.customers SET name='Renamed counterparty' WHERE id=$1`, customer)
	code, body, _ = client.request("GET", path, nil, "")
	expectStatus(t, 409, code, body)

	// An old client can still save its six-place values. Edits to other
	// fields in Studio must carry those values through without rounding.
	legacy := map[string]any{"expected_version": 5, "gmp": "5.123456", "subject2_pricing_factor": "0.801234",
		"expected_applications": map[string]any{}, "change_reason": "Legacy precision"}
	code, body, _ = client.request("PUT", base+"/ipos/"+ipo+"/analytics-assumptions", legacy, "")
	expectStatus(t, 200, code, body)
	if body["position"] != nil || body["shareholder_lots"] != float64(5) {
		t.Fatal(body)
	}
	legacy["expected_version"] = 6
	legacy["shareholder_lots"], legacy["shareholder_forecast"] = 5, map[string]any{}
	var wg sync.WaitGroup
	var statuses [2]int
	for i := range statuses {
		wg.Go(func() {
			statuses[i], _, _ = client.request("PUT", pathInputs, legacy, "")
		})
	}
	wg.Wait()
	if statuses != [2]int{200, 409} && statuses != [2]int{409, 200} {
		t.Fatal("concurrent edits", statuses)
	}
	code, body, _ = client.request("GET", base+"/ipos/"+ipo+"/analytics-assumptions", nil, "")
	expectStatus(t, 200, code, body)
	if body["gmp"] != "5.123456" || body["subject2_pricing_factor"] != "0.801234" ||
		body["shareholder_forecast"] != nil || body["shareholder_lots"] != float64(5) || body["version"] != float64(7) {
		t.Fatal(body)
	}
	checkStudioListingWindow(t, client, base, ipo, exec)
}

func checkStudioListingWindow(t *testing.T, client testClient, base, traded string, exec func(string, ...any)) {
	t.Helper()
	exec(`WITH d AS (SELECT (now() AT TIME ZONE 'Asia/Kolkata')::date AS today)
	INSERT INTO ipo_pos.ipos(code,name,listing_on,source_status,timeline)
	SELECT code, code, today+days, status,
	    CASE WHEN code='WINDOW-TIMELINE' THEN jsonb_build_object('ipo listing',
	        jsonb_build_object('precision','date','value',today-1)) ELSE '{}'::jsonb END
	FROM d, (VALUES ('WINDOW-TBA',NULL,NULL), ('WINDOW-FUTURE',1,NULL),
	    ('WINDOW-TODAY',0,NULL), ('WINDOW-YESTERDAY',-1,NULL), ('WINDOW-OLD',-2,NULL),
	    ('WINDOW-TIMELINE',NULL,NULL), ('WINDOW-POSTPONED',1,'postponed'),
	    ('WINDOW-WITHDRAWN',1,'withdrawn')) AS issues(code,days,status)`)
	exec(`UPDATE ipo_pos.ipos SET listing_on=(now() AT TIME ZONE 'Asia/Kolkata')::date-2 WHERE id=$1`, traded)
	code, body, _ := client.request("GET", base+"/studio", nil, "")
	expectStatus(t, 200, code, body)
	seen := map[string]any{}
	for _, row := range body["desk"].(map[string]any)["ipos"].([]any) {
		issue := row.(map[string]any)
		if slot, ok := issue["identity_slot"].(float64); !ok || slot < 0 || slot > 511 {
			t.Fatalf("invalid Studio identity for %v: %v", issue["id"], issue["identity_slot"])
		}
		seen[issue["code"].(string)] = issue["on_dashboard"]
		if issue["id"] == traded {
			seen["traded"] = issue["on_dashboard"]
		}
	}
	for _, key := range []string{"WINDOW-TBA", "WINDOW-FUTURE", "WINDOW-TODAY", "WINDOW-YESTERDAY", "WINDOW-TIMELINE"} {
		if seen[key] != true {
			t.Errorf("%s missing from Home: %v", key, seen)
		}
	}
	for _, key := range []string{"WINDOW-OLD", "WINDOW-POSTPONED", "WINDOW-WITHDRAWN"} {
		if _, found := seen[key]; found {
			t.Errorf("unexpected untraded IPO %s", key)
		}
	}
	if seen["traded"] != false {
		t.Errorf("older traded IPO should remain available only outside Home: %v", seen)
	}
}

func TestStudioShareholderLots(t *testing.T) {
	for _, tc := range []struct {
		multiple                                int
		expected, probability, allotted, r1, r2 string
	}{
		{1, "1000.000000", "1.00000000", "1000.000000", "50000", "40000"},
		{2, "500.000000", "1.00000000", "500.000000", "25000", "20000"},
		{5, "200.000000", "1.00000000", "200.000000", "10000", "8000"},
		{10, "100.000000", "1.00000000", "100.000000", "5000", "4000"},
		{20, "50.000000", "0.50000000", "100.000000", "2500", "4000"},
		{50, "20.000000", "0.20000000", "100.000000", "1000", "4000"},
		{100, "10.000000", "0.10000000", "100.000000", "500", "4000"},
	} {
		p := livePosition{LotSize: 100, GMP: new("50"), Factor: "0.8", ShareholderAvailability: "available", ShareholderReservedShares: "10000", ShareholderForecast: &shareholderForecast{strconv.Itoa(tc.multiple * 10000), "1000"}}
		if err := p.buildGuidance(); err != nil {
			t.Fatal(err)
		}
		r := p.Guidance["SHAREHOLDER"]
		if *r.Expected != tc.expected || *r.Chance != tc.probability || *r.Allotted != tc.allotted || *r.R1 != tc.r1 || *r.R2 != tc.r2 {
			t.Fatal(tc.multiple, r)
		}
		b := positionBucket{Form: "SHAREHOLDER", Subject: "subject_2", AgreedAmount: "-121.255"}
		if err := forecastPositionBucket(&p, &b, big.NewRat(-2, 1), big.NewRat(-50, 1)); err != nil {
			t.Fatal(err)
		}
		if *b.Subject2Rate != "-"+tc.r2 || tc.multiple == 20 && (*b.PremiumCost != "-60.63" || *b.Shares != "-100.000000") {
			t.Fatal(tc, b)
		}
		p.GMP = new("0")
		if err := p.buildGuidance(); err != nil || *p.Guidance["SHAREHOLDER"].R2 != "0" {
			t.Fatal(err)
		}
	}
}

func checkStudioRead(t *testing.T, client testClient, base, ipo string) {
	t.Helper()
	code, home, _ := client.request("GET", base+"/studio", nil, "")
	expectStatus(t, 200, code, home)
	stamp := field(t, home, "stamp")
	// Installed Studio clients validate this shape before reading the new identity field.
	parts := strings.Split(stamp, ".")
	if len(parts) != 3 || parts[0] != home["revision"] || parts[2] != home["date"] {
		t.Fatalf("invalid Studio snapshot stamp %q", stamp)
	}
	code, cached, _ := client.request("GET", base+"/studio?since="+stamp, nil, "")
	expectStatus(t, 200, code, cached)
	if cached["unchanged"] != true || cached["desk"] != nil {
		t.Fatal(cached)
	}
	code, body, _ := client.request("GET", base+"/studio/history?stamp=stale", nil, "")
	expectStatus(t, 409, code, body)
	path := base + "/studio/history?stamp=" + stamp + "&ipo=" + ipo + "&search=Sync&form=RETAIL"
	code, body, _ = client.request("GET", path+"&side=buy", nil, "")
	expectStatus(t, 200, code, body)
	items := body["items"].([]any)
	if len(items) != 1 || field(t, items[0].(map[string]any), "total") != "-25.63" {
		t.Fatal(body)
	}
	code, body, _ = client.request("GET", path+"&side=sell", nil, "")
	expectStatus(t, 200, code, body)
	if len(body["items"].([]any)) != 0 {
		t.Fatal(body)
	}
}

func TestStudioCatalogueLotChanges(t *testing.T) {
	p := livePosition{LotSize: 150, MaxShareholderLots: 10, ShareholderLots: new(int64(4)), GMP: new("-5"), Factor: "0.8",
		ShareholderReservedShares: "10000", ShareholderForecast: &shareholderForecast{"1000", "400"}}
	if err := p.buildGuidance(); err != nil {
		t.Fatal(err)
	}
	g := p.Guidance["SHAREHOLDER"]
	if *g.Expected != "600.000000" || *g.R1 != "-3000" || *g.R2 != "-2400" || p.ShareholderForecast.SharesPerBid != "400" {
		t.Fatal(g)
	}
	p.MaxShareholderLots = 3
	if err := p.buildGuidance(); err != nil || len(p.Guidance) > 0 {
		t.Fatal("ineligible lot selection must not quote", err)
	}
	p.ShareholderLots = nil
	if err := p.buildGuidance(); err != nil || *p.Guidance["SHAREHOLDER"].Expected != "400.000000" {
		t.Fatal("legacy forecast changed", err)
	}
}
