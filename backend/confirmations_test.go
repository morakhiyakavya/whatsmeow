package main

import (
	"database/sql"
	"strconv"
	"sync"
	"testing"
)

func testConfirmationAPI(t *testing.T, db, runtime *sql.DB, admin, cashier, other testClient, business, otherBusiness string, request map[string]any) {
	admin.t, cashier.t, other.t = t, t, t
	base := "/api/businesses/" + business
	create := func(c testClient, label string) string {
		status, obj, _ := c.request("POST", base+"/whatsapp-accounts", map[string]string{"label": label}, "")
		expectStatus(t, 201, status, obj)
		return field(t, obj, "id")
	}
	account := create(cashier, "POS fixture sender")
	wrongOwner := create(admin, "Other staff sender")
	body := cloneMap(request)
	body["whatsapp_account_id"] = account
	status, obj, _ := cashier.request("POST", base+"/transactions", body, "unpaired-confirmation")
	expectStatus(t, 409, status, obj)
	if _, err := db.Exec(`UPDATE ipo_pos.whatsapp_accounts SET device_jid='919000001003:55@s.whatsapp.net',phone_number='+919000001003' WHERE id=$1`, account); err != nil {
		t.Fatal(err)
	}
	status, obj, _ = cashier.request("POST", base+"/transactions", body, "pos-confirmation")
	expectStatus(t, 201, status, obj)
	id := field(t, obj, "id")
	receipt := obj["whatsapp_confirmation"].(map[string]any)
	if field(t, receipt, "status") != "pending" || field(t, receipt, "recipient_phone_number") != "+919000001010" || receipt["sender_device_jid"] != nil {
		t.Fatal("confirmation recipient/status is incorrect or exposes a session binding")
	}
	if field(t, receipt, "body") != "FIXTURE IPO 20 CE 2.5 shares 250 na premium ma BUY" {
		t.Fatal("receipt was not composed from the persisted sale")
	}
	t.Run("retry only requeues an unsent receipt for its owner", func(t *testing.T) {
		status, obj, _ := cashier.request("POST", base+"/transactions", body, "pos-confirmation-retry")
		expectStatus(t, 201, status, obj)
		retryID := field(t, obj, "id")
		path := base + "/transactions/" + retryID + "/confirmation/retry?version=1"
		status, obj, _ = cashier.request("POST", path, nil, "")
		expectStatus(t, 409, status, obj)
		if _, err := db.Exec(`UPDATE ipo_pos.transaction_confirmations SET status='failed',error_code='recipient_changed',
			recipient_phone_number='+919000001011' WHERE transaction_id=$1`, retryID); err != nil {
			t.Fatal(err)
		}
		status, obj, _ = cashier.request("POST", path, nil, "")
		expectStatus(t, 409, status, obj)
		if _, err := db.Exec(`UPDATE ipo_pos.transaction_confirmations SET recipient_phone_number='+919000001010' WHERE transaction_id=$1`, retryID); err != nil {
			t.Fatal(err)
		}
		status, obj, _ = admin.request("POST", path, nil, "")
		expectStatus(t, 409, status, obj)
		status, obj, _ = cashier.request("POST", path, nil, "")
		expectStatus(t, 200, status, obj)
		if field(t, obj, "status") != "pending" || field(t, obj, "transaction_id") != retryID || obj["sender_device_jid"] != nil {
			t.Fatalf("retry did not return the original queued confirmation: %v", obj)
		}
		status, obj, _ = cashier.request("POST", path, nil, "")
		expectStatus(t, 409, status, obj)
		if _, err := db.Exec(`UPDATE ipo_pos.transaction_confirmations SET status='uncertain',
			wa_message_id='retry-fixture-unconfirmed',attempted_at=now() WHERE transaction_id=$1`, retryID); err != nil {
			t.Fatal(err)
		}
		status, obj, _ = cashier.request("POST", path, nil, "")
		expectStatus(t, 409, status, obj)
	})
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			status, obj, _ := cashier.request("POST", base+"/transactions", body, "pos-confirmation")
			expectStatus(t, 200, status, obj)
			if field(t, obj, "id") != id {
				t.Error("replay created another sale")
			}
		})
	}
	wg.Wait()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM ipo_pos.transaction_confirmations WHERE business_id=$1 AND transaction_id=$2`, business, id).Scan(&count); err != nil || count != 1 {
		t.Fatal("retry duplicated confirmation intent")
	}
	for i, invalid := range []map[string]any{
		{"whatsapp_account_id": wrongOwner}, {"whatsapp_account_id": "invalid"},
		{"customer_id": "00000000-0000-0000-0000-000000000001"}, {"message_body": "Forged receipt"},
	} {
		changed := cloneMap(body)
		for key, value := range invalid {
			changed[key] = value
		}
		status, obj, _ = cashier.request("POST", base+"/transactions", changed, "bad-confirmation-"+strconv.Itoa(i))
		if invalid["whatsapp_account_id"] == wrongOwner {
			expectStatus(t, 403, status, obj)
		} else {
			expectStatus(t, 400, status, obj)
		}
	}
	changed := cloneMap(body)
	changed["whatsapp_account_id"] = wrongOwner
	status, obj, _ = cashier.request("POST", base+"/transactions", changed, "pos-confirmation")
	expectStatus(t, 409, status, obj)
	status, obj, _ = cashier.request("GET", base+"/transactions/"+id+"/confirmation", nil, "")
	expectStatus(t, 200, status, obj)
	status, obj, _ = other.request("GET", "/api/businesses/"+otherBusiness+"/transactions/"+id+"/confirmation", nil, "")
	expectStatus(t, 404, status, obj)
	status, obj, _ = cashier.request("POST", base+"/customers", map[string]string{"name": "No recipient phone"}, "")
	expectStatus(t, 201, status, obj)
	changed = cloneMap(body)
	changed["customer_id"] = field(t, obj, "id")
	status, obj, _ = cashier.request("POST", base+"/transactions", changed, "missing-recipient")
	expectStatus(t, 409, status, obj)
	if err := db.QueryRow(`SELECT count(*) FROM ipo_pos.transactions WHERE business_id=$1 AND idempotency_key IN ('missing-recipient','unpaired-confirmation')`, business).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed intent left a sale behind")
	}
	if _, err := runtime.Exec(`UPDATE ipo_pos.transaction_confirmations SET status='sent' WHERE business_id=$1`, business); err == nil {
		t.Fatal("runtime API role can forge delivery status")
	}
}

func testConfirmationFormatting(t *testing.T, db *sql.DB, owner testClient, business string, request map[string]any) {
	owner.t = t
	base := "/api/businesses/" + business
	status, obj, _ := owner.request("POST", base+"/whatsapp-accounts", map[string]string{"label": "Message format fixture"}, "")
	expectStatus(t, 201, status, obj)
	account := field(t, obj, "id")
	if _, err := db.Exec(`UPDATE ipo_pos.whatsapp_accounts SET device_jid='919000001001:77@s.whatsapp.net',phone_number='+919000001001' WHERE id=$1`, account); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, form, category, quantity, rate, want string
		cepe                                       *string
	}{
		{name: "no category", form: "RETAIL", category: "none", quantity: "10", rate: "250", want: "FIXTURE IPO RETAIL ALLOTTED 10 FROM 250 MA BUY."},
		{name: "default category", form: "SHNI", quantity: "-10", rate: "250.500000", want: "FIXTURE IPO SHNI ALLOTTED 10 FROM 250.5 MA SELL."},
		{name: "retail 199 no category", form: "RETAIL_199", category: "none", quantity: "10", rate: "250", want: "FIXTURE IPO RETAIL 199 ALLOTTED 10 FROM 250 MA BUY."},
		{name: "BHNI no category", form: "BHNI", category: "none", quantity: "10", rate: "250", want: "FIXTURE IPO BHNI ALLOTTED 10 FROM 250 MA BUY."},
		{name: "shareholder no category", form: "SHAREHOLDER", category: "none", quantity: "10", rate: "250", want: "FIXTURE IPO SHAREHOLDER ALLOTTED 10 FROM 250 MA BUY."},
		{name: "shareholder subject 1", form: "SHAREHOLDER", category: "subject_1", quantity: "10", rate: "250", want: "FIXTURE IPO SHAREHOLDER SUB 1 10 FROM 250 MA BUY."},
		{name: "shareholder subject 2", form: "SHAREHOLDER", category: "subject_2", quantity: "-2.5", rate: "-250", want: "FIXTURE IPO SHAREHOLDER SUB 2 2.5 FROM -250 MA SELL."},
		{name: "subject 2 and zero rate", form: "BHNI", category: "subject_2", quantity: "1", rate: "0", want: "FIXTURE IPO BHNI SUB 2 1 FROM 0 MA BUY."},
		{name: "retail subject 1 buy", form: "RETAIL", category: "subject_1", quantity: "10", rate: "500", want: "FIXTURE IPO RETAIL SUB 1 10 FROM 500 MA BUY."},
		{name: "retail subject 1 sell", form: "RETAIL", category: "subject_1", quantity: "-10", rate: "500", want: "FIXTURE IPO RETAIL SUB 1 10 FROM 500 MA SELL."},
		{name: "negative rate", form: "SHARES", category: "subject_1", quantity: "0.000001", rate: "-0.123456", want: "FIXTURE IPO 0.000001 SHARES -0.123456 na premium ma BUY."},
		{name: "shares subject 2", form: "SHARES", category: "subject_2", quantity: "-10", rate: "250", want: "FIXTURE IPO 10 SHARES 250 na premium ma SELL."},
		{name: "shares no category", form: "SHARES", category: "none", quantity: "10", rate: "250", want: "FIXTURE IPO 10 SHARES 250 na premium ma BUY."},
		{name: "CE subject 2", form: "CE", category: "subject_2", quantity: "10", rate: "250", cepe: new("20"), want: "FIXTURE IPO 20 CE 10 shares 250 na premium ma BUY"},
		{name: "CE no category", form: "CE", category: "none", quantity: "10", rate: "250", cepe: new("20"), want: "FIXTURE IPO 20 CE 10 shares 250 na premium ma BUY"},
		{name: "PE value", form: "PE", category: "subject_2", quantity: "-2.5", rate: "-250", cepe: new("-20.500000"), want: "FIXTURE IPO -20.5 PE 2.5 shares -250 na premium ma SELL"},
		{name: "PE subject 1", form: "PE", category: "subject_1", quantity: "10", rate: "250", cepe: new("40"), want: "FIXTURE IPO 40 PE 10 shares 250 na premium ma BUY"},
		{name: "PE no category", form: "PE", category: "none", quantity: "10", rate: "250", cepe: new("20"), want: "FIXTURE IPO 20 PE 10 shares 250 na premium ma BUY"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := owner
			client.t = t
			body := cloneMap(request)
			body["whatsapp_account_id"] = account
			body["form_type_code"], body["category"], body["ce_pe_value"] = test.form, test.category, test.cepe
			body["quantity"], body["rate"] = test.quantity, test.rate
			status, obj, _ := client.request("POST", base+"/transactions", body, "confirmation-format-"+test.name)
			expectStatus(t, 201, status, obj)
			if got := field(t, obj["whatsapp_confirmation"].(map[string]any), "body"); got != test.want {
				t.Fatalf("body=%q, want %q", got, test.want)
			}
		})
	}
}
