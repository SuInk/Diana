// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/internal/backup"
	"github.com/SuInk/diana/model/storage"
	"github.com/gin-gonic/gin"
)

func TestDataBackupHTTP(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", "")
	s := backup.Store{DB: filepath.Join(t.TempDir(), "app.db"), Version: "dev"}
	db, err := storage.NewSQLiteStore(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := NewAuthManager(db)
	if _, err = manager.Bootstrap("demo", "sample-password"); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(manager.Middleware())
	RegisterDataBackup(router, s, db)
	request := func(method, path, session, kind string, r io.Reader, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/system/backup"+path, r)
		req.Header.Set("Content-Type", kind)
		req.AddCookie(&http.Cookie{Name: authCookieName, Value: session})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s got %d: %.300s", path, w.Code, w.Body.Bytes())
		}
		return w
	}
	request("GET", "", "", "", nil, 401)
	request("POST", "/export", "", "", nil, 401)
	request("POST", "/import", "", "multipart/form-data", nil, 401)
	login := func() string {
		token, err := manager.Login("demo", "sample-password")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	first, second := login(), login()
	jsonBody := func(path, session, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return request("POST", path, session, "application/json", strings.NewReader(body), status)
	}
	requestID := func(w *httptest.ResponseRecorder) string {
		var preview backup.Preview
		if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || preview.ID == "" {
			t.Fatal(w.Body.String())
		}
		return preview.ID
	}
	crossSite := httptest.NewRequest("POST", "/api/system/backup/export", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	crossSite.AddCookie(&http.Cookie{Name: authCookieName, Value: first})
	blocked := httptest.NewRecorder()
	router.ServeHTTP(blocked, crossSite)
	if blocked.Code != http.StatusForbidden {
		t.Fatalf("cross-site export returned %d", blocked.Code)
	}
	id := requestID(request("POST", "/export", first, "application/json", nil, 200))
	url := "/download?id=" + id
	request("GET", url, second, "", nil, 404)
	download := request("GET", url, first, "", nil, 200)
	if download.Header().Get("Cache-Control") != "no-store" || !strings.Contains(download.Header().Get("Content-Disposition"), ".tar.gz") {
		t.Fatal(download.Header())
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("backup", "copy.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(part, download.Body); err != nil {
		t.Fatal(err)
	}
	if err = mw.Close(); err != nil {
		t.Fatal(err)
	}
	preview := requestID(request("POST", "/import", first, mw.FormDataContentType(), &buf, 200))
	body := `{"id":"` + preview + `"}`
	jsonBody("/confirm", second, body, 409)
	jsonBody("/confirm", first, body, 200)
	if p, err := s.Pending(); err != nil || p == nil || p.ID != preview {
		t.Fatal(p, err)
	}
	jsonBody("/cancel", first, body, 200)
	if p, err := s.Pending(); err != nil || p != nil {
		t.Fatal(p, err)
	}
}
