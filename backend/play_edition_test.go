package main

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestPlayEditionIntegration(t *testing.T) {
	dsn := os.Getenv("IPO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use database/Test-Schema.ps1 -WithApiTests")
	}
	owner, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	ctx := context.Background()
	var role, database string
	if err := owner.QueryRow("SELECT current_user,current_database()").Scan(&role, &database); err != nil || role != "schema_test" {
		t.Fatal("this test requires the disposable schema_test cluster")
	}
	grants, err := os.ReadFile("../database/api_grants.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, err = owner.Exec("CREATE ROLE ipo_play_test NOLOGIN;" + strings.NewReplacer(
		`:"api_role"`, pgx.Identifier{"ipo_play_test"}.Sanitize(),
		`:"database_name"`, pgx.Identifier{database}.Sanitize()).Replace(string(grants)))
	if err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["role"] = "ipo_play_test"
	db := stdlib.OpenDB(*config)
	defer db.Close()
	const phone = "+919000003911"
	const oldPassword = "fixture-password-old"
	const newPassword = "fixture-password-new"
	if err := bootstrapAdmin(ctx, db, configuration{BusinessName: "Play fixture", AdminName: "Play admin",
		AdminPhone: phone, AdminPassword: oldPassword}); err != nil {
		t.Fatal(err)
	}
	play, err := newAPI(db)
	if err != nil {
		t.Fatal(err)
	}
	play.playEdition = true
	private, err := newAPI(db)
	if err != nil {
		t.Fatal(err)
	}
	private.passwordLogin = true
	playRoutes, privateRoutes := play.routes(), private.routes()
	playServer, privateServer := httptest.NewServer(playRoutes), httptest.NewServer(privateRoutes)
	defer playServer.Close()
	defer privateServer.Close()
	playClient := testClient{t: t, URL: playServer.URL, HTTP: playServer.Client()}
	privateClient := testClient{t: t, URL: privateServer.URL, HTTP: privateServer.Client()}
	login := func(client testClient, path, password string, want int) map[string]any {
		t.Helper()
		status, result, _ := client.request("POST", path, map[string]any{"phone_number": phone,
			"password": password, "device_name": "Fixture device"}, "")
		expectStatus(t, want, status, result)
		return result
	}
	login(playClient, "/api/auth/password", "wrong-password", 401)
	playSession := login(playClient, "/api/auth/password", oldPassword, 200)
	playClient.Token = field(t, playSession, "access_token")
	privateClient.Token = field(t, login(privateClient, "/api/login", oldPassword, 200), "access_token")
	combined, err := withPlayRoutes(privateRoutes, db, "test")
	if err != nil {
		t.Fatal(err)
	}
	shared := httptest.NewServer(combined)
	defer shared.Close()
	playClient.URL, playClient.HTTP = shared.URL+"/play", shared.Client()
	privateClient.URL, privateClient.HTTP = shared.URL, shared.Client()
	for _, client := range []testClient{privateClient, playClient} {
		status, body, headers := client.request("GET", "/health", nil, "")
		expectStatus(t, 200, status, body)
		if headers.Get("X-Venweb-Studio-Identities") != "1" {
			t.Errorf("Studio identity support missing on %s", client.URL)
		}
		if headers.Get("X-Venweb-Studio-Contact-Aliases") != "1" {
			t.Errorf("Studio contact alias support missing on %s", client.URL)
		}
		if headers.Get("X-Venweb-Studio-Contact-Usage") != "1" {
			t.Errorf("Studio contact usage support missing on %s", client.URL)
		}
	}
	for _, path := range []string{"/api/auth/password", "/play/api/auth/whatsapp/start", "/play/api/login", "/play/internal/jobs/ipo-refresh"} {
		recorder := httptest.NewRecorder()
		combined.ServeHTTP(recorder, httptest.NewRequest("POST", path, nil))
		if recorder.Code != 404 {
			t.Fatalf("unexpected route %s: %d", path, recorder.Code)
		}
	}
	for _, server := range []struct {
		client testClient
		token  string
	}{{playClient, privateClient.Token}, {privateClient, playClient.Token}} {
		server.client.Token = server.token
		status, result, _ := server.client.request("GET", "/api/me", nil, "")
		expectStatus(t, 401, status, result)
	}
	refresh := map[string]string{"refresh_token": field(t, playSession, "refresh_token")}
	status, result, _ := privateClient.request("POST", "/api/auth/refresh", refresh, "")
	expectStatus(t, 401, status, result)
	status, renewed, _ := playClient.request("POST", "/api/auth/refresh", refresh, "")
	expectStatus(t, 200, status, renewed)
	if field(t, renewed, "session_id") != field(t, playSession, "session_id") {
		t.Fatal("rotation changed the session ID")
	}
	status, result, _ = playClient.request("POST", "/api/auth/refresh", refresh, "")
	expectStatus(t, 401, status, result)
	playClient.Token = field(t, renewed, "access_token")
	status, result, _ = playClient.request("GET", "/api/me", nil, "")
	expectStatus(t, 200, status, result)
	business := field(t, result["businesses"].([]any)[0].(map[string]any), "id")
	base := "/api/businesses/" + business
	for _, route := range []struct {
		method, path string
	}{{"POST", "/api/auth/whatsapp/start"}, {"POST", "/api/auth/device-tokens"},
		{"GET", base + "/whatsapp-accounts"}, {"GET", base + "/android-update"}} {
		request := httptest.NewRequest(route.method, route.path, nil)
		request.Header.Set("Authorization", "Bearer "+playClient.Token)
		response := httptest.NewRecorder()
		playRoutes.ServeHTTP(response, request)
		if response.Code != 404 {
			t.Fatalf("private route %s was exposed through Play: %d", route.path, response.Code)
		}
	}

	status, result, _ = playClient.request("POST", base+"/customers", map[string]string{"name": "Fixture buyer", "phone_number": "+919000003912"}, "")
	expectStatus(t, 201, status, result)
	customerID := field(t, result, "id")
	status, result, _ = playClient.request("POST", base+"/ipos", map[string]string{"code": "PLAY-FIXTURE", "name": "Play Fixture"}, "")
	expectStatus(t, 201, status, result)
	ipoID := field(t, result, "id")
	trade := map[string]any{"ipo_id": ipoID, "customer_id": customerID, "occurred_at": "2026-12-07T10:00:00+05:30",
		"form_type_code": "RETAIL", "category": "none", "quantity": "2", "rate": "150"}
	status, result, _ = playClient.request("POST", base+"/transactions", trade, "play-no-share")
	expectStatus(t, 201, status, result)
	if _, exists := result["whatsapp_draft"]; exists {
		t.Fatal("a transaction with sharing off returned a draft")
	}
	trade["share_receipt"] = true
	status, result, _ = privateClient.request("POST", base+"/transactions", trade, "play-on-private")
	expectStatus(t, 400, status, result)
	trade["whatsapp_account_id"] = "11111111-1111-4111-8111-111111111111"
	status, result, _ = playClient.request("POST", base+"/transactions", trade, "play-no-worker")
	expectStatus(t, 400, status, result)
	delete(trade, "whatsapp_account_id")
	status, result, _ = playClient.request("POST", base+"/transactions", trade, "play-with-share")
	expectStatus(t, 201, status, result)
	id := field(t, result, "id")
	checkDraft := func(result map[string]any, text string) {
		t.Helper()
		draft, ok := result["whatsapp_draft"].(map[string]any)
		if !ok || draft["phone_number"] != "+919000003912" || draft["body"] != text || result["whatsapp_confirmation"] != nil {
			t.Fatalf("unexpected draft: %v", result)
		}
	}
	checkDraft(result, "PLAY FIXTURE RETAIL ALLOTTED 2 FROM 150 MA BUY.")
	status, result, _ = playClient.request("POST", base+"/transactions", trade, "play-with-share")
	expectStatus(t, 200, status, result)
	checkDraft(result, "PLAY FIXTURE RETAIL ALLOTTED 2 FROM 150 MA BUY.")
	trade["expected_version"], trade["rate"] = 1, "160"
	status, result, _ = playClient.request("PUT", base+"/transactions/"+id, trade, "")
	expectStatus(t, 200, status, result)
	checkDraft(result, "Trade updated: PLAY FIXTURE RETAIL ALLOTTED 2 FROM 160 MA BUY.")
	delete(trade, "expected_version")
	trade["rate"] = "150"
	status, result, _ = playClient.request("POST", base+"/transactions", trade, "play-with-share")
	expectStatus(t, 200, status, result)
	if result["whatsapp_draft"] != nil {
		t.Fatal("a stale receipt was offered after revision")
	}
	route := base + "/transactions?studio=1&side=sell"
	trade["quantity"] = "-2.501"
	status, result, _ = playClient.request("POST", route, trade, "studio-trade")
	expectStatus(t, 400, status, result)
	trade["quantity"] = "-2.50"
	status, result, _ = playClient.request("POST", route, trade, "studio-trade")
	expectStatus(t, 201, status, result)
	studioID := field(t, result["transaction"].(map[string]any), "id")
	checkPage := func(count int) {
		t.Helper()
		home := result["home"].(map[string]any)
		history := result["history"].(map[string]any)
		if history["stamp"] != home["stamp"] || history["count"] != float64(count) || len(home["desk"].(map[string]any)["favourites"].([]any)) == 0 {
			t.Fatal(result)
		}
		if count > 0 {
			row := history["items"].([]any)[0].(map[string]any)
			if row["mine"] != true || row["customer_id"] != trade["customer_id"] || row["occurred_at"] == nil || row["total"] != "-375.00" {
				t.Fatal(row)
			}
		}
	}
	checkPage(1)
	status, result, _ = playClient.request("POST", route, trade, "studio-trade")
	expectStatus(t, 200, status, result)
	checkPage(1)
	trade["quantity"], trade["expected_version"] = "2", 1
	status, result, _ = playClient.request("PUT", base+"/transactions/"+studioID+"?studio=1&side=sell", trade, "")
	expectStatus(t, 200, status, result)
	checkPage(0)
	cancel := map[string]any{"expected_version": 2, "share_receipt": true, "expected_recipient": "+919000003911"}
	status, result, _ = playClient.request("POST", base+"/transactions/"+studioID+"/cancel?studio=1&side=sell", cancel, "")
	expectStatus(t, 409, status, result)
	cancel["expected_recipient"] = "+919000003912"
	status, result, _ = playClient.request("POST", base+"/transactions/"+studioID+"/cancel?studio=1&side=sell", cancel, "")
	expectStatus(t, 200, status, result)
	checkPage(0)
	checkDraft(result["transaction"].(map[string]any), "Trade deleted: PLAY FIXTURE RETAIL ALLOTTED 2 FROM 150 MA BUY.")
	status, result, _ = playClient.request("GET", base+"/customers?q=3912", nil, "")
	expectStatus(t, 200, status, result)
	if len(result["items"].([]any)) != 1 {
		t.Fatal(result)
	}
	var queued int
	if err := owner.QueryRow("SELECT count(*) FROM ipo_pos.transaction_confirmations WHERE business_id=$1", business).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("Play saved a worker job: count=%d, error=%v", queued, err)
	}
	if err := setPlayPassword(ctx, owner, phone, strings.NewReader(newPassword+"\n")); err != nil {
		t.Fatal(err)
	}
	status, result, _ = playClient.request("GET", "/api/me", nil, "")
	expectStatus(t, 401, status, result)
	status, result, _ = privateClient.request("GET", "/api/me", nil, "")
	expectStatus(t, 200, status, result)
	login(playClient, "/api/auth/password", oldPassword, 401)
	login(playClient, "/api/auth/password", newPassword, 200)
}
