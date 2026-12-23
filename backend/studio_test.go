package main

import (
	"math/big"
	"strconv"
	"testing"
	"time"
)

func checkStudioEdits(t *testing.T, client testClient, base, ipo, customer string, exec func(string, ...any)) {
	t.Helper()
	exec(`UPDATE ipo_pos.ipos SET lot_size=100,metadata='{"shareholder_max_lots":10}' WHERE id=$1`, ipo)
	exec(`INSERT INTO ipo_pos.ipo_reservations(ipo_id,category,reserved_shares,basis,source_url,observed_at)
           VALUES($1,'Shareholder',10000,'shares','https://example.test',now())`, ipo)
	exec(`SELECT ipo_pos.capture_ipo_dashboard_basis($1)`, ipo)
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
		code, body, _ := client.request("PUT", base+"/ipos/"+ipo+"/analytics-assumptions", data, "")
		expectStatus(t, want, code, body)
	}
	put(1, 11, 400)
	put(1, 10, 200)
	put(1, 5, 409)
	put(2, 5, 200)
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
	code, body, _ := client.request("GET", path, nil, "")
	expectStatus(t, 409, code, body)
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
