package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestAndroidUpdateRelease(t *testing.T) {
	dir := t.TempDir()
	business := actor{BusinessID: "10000000-0000-4000-8000-000000000001"}
	a := &api{androidUpdateDir: dir, androidUpdateBusinessID: business.BusinessID}
	path := "/api/businesses/" + business.BusinessID + "/android-update"
	get := func(user actor, query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.androidUpdate(w, httptest.NewRequest(http.MethodGet, path+query, nil), user)
		return w
	}
	if w := get(business, ""); w.Code != http.StatusNoContent {
		t.Fatalf("empty release returned %d", w.Code)
	}
	apk := []byte("test APK bytes")
	release := androidRelease{Version: 10, SHA256: fmt.Sprintf("%x", sha256.Sum256(apk)), Size: int64(len(apk))}
	manifest, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	if w := get(business, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing APK returned %d", w.Code)
	}
	if err := os.WriteFile(filepath.Join(dir, "10-"+release.SHA256+".apk"), apk, 0600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("anonymous update request returned %d", w.Code)
	}
	if w := get(actor{BusinessID: "other"}, "?sha256="+release.SHA256); w.Code != http.StatusNoContent {
		t.Fatalf("non-pilot download returned %d", w.Code)
	}
	w = get(business, "")
	var got androidRelease
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got != release {
		t.Fatalf("release metadata response %d: %s", w.Code, w.Body)
	}
	if w := get(business, "?sha256=stale"); w.Code != http.StatusNotFound {
		t.Fatalf("stale download returned %d", w.Code)
	}
	w = get(business, "?sha256="+release.SHA256)
	if w.Code != http.StatusOK || w.Body.String() != string(apk) || w.Header().Get("Content-Type") != "application/vnd.android.package-archive" {
		t.Fatalf("download response %d: %s", w.Code, w.Body)
	}
}
