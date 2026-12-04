package main

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type androidRelease struct {
	Version int64  `json:"version_code"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

func (a *api) androidUpdate(w http.ResponseWriter, r *http.Request, user actor) {
	if a.androidUpdateDir == "" || (a.androidUpdateBusinessID != "" && user.BusinessID != a.androidUpdateBusinessID) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	manifest, err := os.Open(filepath.Join(a.androidUpdateDir, "latest.json"))
	if os.IsNotExist(err) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "update_unavailable", "The update is temporarily unavailable.")
		return
	}
	defer manifest.Close()
	var release androidRelease
	contents, err := io.ReadAll(io.LimitReader(manifest, 4097))
	if err != nil || len(contents) > 4096 || json.Unmarshal(contents, &release) != nil ||
		release.Version <= 0 || release.Version > 2100000000 || release.Size <= 0 || release.Size > 32<<20 {
		fail(w, http.StatusServiceUnavailable, "update_unavailable", "The update is temporarily unavailable.")
		return
	}
	digest, err := hex.DecodeString(release.SHA256)
	if err != nil || len(digest) != 32 {
		fail(w, http.StatusServiceUnavailable, "update_unavailable", "The update is temporarily unavailable.")
		return
	}
	version := strconv.FormatInt(release.Version, 10)
	requested := r.URL.Query().Get("sha256")
	if requested != "" && requested != release.SHA256 {
		fail(w, http.StatusNotFound, "update_changed", "Check for the latest update again.")
		return
	}
	apk, err := os.Open(filepath.Join(a.androidUpdateDir, version+"-"+release.SHA256+".apk"))
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "update_unavailable", "The update is temporarily unavailable.")
		return
	}
	defer apk.Close()
	info, err := apk.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != release.Size {
		fail(w, http.StatusServiceUnavailable, "update_unavailable", "The update is temporarily unavailable.")
		return
	}
	if requested == "" {
		writeJSON(w, http.StatusOK, release)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	http.ServeContent(w, r, "venweb.apk", time.Time{}, apk)
}
