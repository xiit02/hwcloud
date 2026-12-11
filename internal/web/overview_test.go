package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOverviewEndpointReturnsStructuredDashboardJSON(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", dir)
	pointsCachePathOverride = dir + "/points_cache.json"
	defer func() { pointsCachePathOverride = "" }()

	srv, err := NewServer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.SetTrayMode(true)
	svcLog("[keepalive-bg] test_acc 已主动触活 SSO (auth=201) 与成长中心会话")

	req := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	rec := httptest.NewRecorder()
	srv.handleOverview(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	app, ok := payload["app"].(map[string]any)
	if !ok || app["name"] != "CloudGrow" || app["tray_mode"] != true {
		t.Fatalf("unexpected app block: %+v", payload["app"])
	}
	pipeline, ok := payload["pipeline"].([]any)
	if !ok || len(pipeline) != 7 {
		t.Fatalf("expected 7 pipeline steps, got %d", len(pipeline))
	}
	trend, ok := payload["trend_7d"].([]any)
	if !ok || len(trend) != 7 {
		t.Fatalf("expected 7 trend days, got %d", len(trend))
	}
	logs, ok := payload["logs"].([]any)
	if !ok || len(logs) == 0 {
		t.Fatalf("expected structured logs, got %+v", payload["logs"])
	}
	body := rec.Body.String()
	if !strings.Contains(body, "auth=201") {
		t.Fatalf("expected log preview to contain auth=201")
	}
}

func TestKeepAliveConfigSaveAndValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", dir)
	srv, err := NewServer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if srv.keepAliveMinutes() != 15 {
		t.Fatalf("expected default 15, got %d", srv.keepAliveMinutes())
	}

	// Reject unsupported interval
	badReq := httptest.NewRequest(http.MethodPost, "/api/keepalive/config", strings.NewReader(`{"interval_minutes":5}`))
	badRec := httptest.NewRecorder()
	srv.handleKeepAliveConfig(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported interval, got %d", badRec.Code)
	}

	// Accept valid 30 min interval and persist
	okReq := httptest.NewRequest(http.MethodPost, "/api/keepalive/config", strings.NewReader(`{"interval_minutes":30}`))
	okRec := httptest.NewRecorder()
	srv.handleKeepAliveConfig(okRec, okReq)
	if okRec.Code != http.StatusOK || srv.keepAliveMinutes() != 30 {
		t.Fatalf("expected 30 min saved, code=%d min=%d", okRec.Code, srv.keepAliveMinutes())
	}
	if loadKeepAliveMinutes() != 30 {
		t.Fatalf("expected 30 min persisted on disk, got %d", loadKeepAliveMinutes())
	}
}
