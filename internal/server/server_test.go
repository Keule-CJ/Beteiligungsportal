package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"welldone/internal/auth"
	"welldone/internal/server"
	"welldone/internal/sse"
	"welldone/internal/store"
)

type basicAuthTransport struct {
	base http.RoundTripper
	user string
	pass string
}

func (t *basicAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	cred := base64.StdEncoding.EncodeToString([]byte(t.user + ":" + t.pass))
	clone.Header.Set("Authorization", "Basic "+cred)
	return t.base.RoundTrip(clone)
}

func setupTestServer(t *testing.T) (*httptest.Server, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, secret, err := store.Open(dir, "testpin2026", "")
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	authMgr := auth.NewManager(secret)
	hub := sse.NewHub()
	t.Cleanup(hub.CloseAll)

	basicCfg := server.BasicAuthConfig{
		Enabled:  true,
		Username: "portal",
		Password: "visitor-password",
	}

	srv := server.New(st, authMgr, hub, basicCfg, []byte("<html><body>Welldone</body></html>"))
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, st, dir
}

func TestBasicAuthProtectsAllVisitorRoutes(t *testing.T) {
	ts, _, _ := setupTestServer(t)

	// Healthcheck remains open
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", resp.StatusCode)
	}

	// Unauthenticated visitor blocked from HTML and API
	for _, path := range []string{"/", "/api/state", "/api/auth/me", "/api/events"} {
		r, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("get %s failed: %v", path, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 without basic auth on %s, got %d", path, r.StatusCode)
		}
		if !strings.Contains(r.Header.Get("WWW-Authenticate"), "Basic") {
			t.Fatalf("expected WWW-Authenticate Basic header on %s", path)
		}
	}
}

func TestAuthShareholderProjectCRUDAndPersistence(t *testing.T) {
	ts, _, dir := setupTestServer(t)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		Transport: &basicAuthTransport{
			base: http.DefaultTransport,
			user: "portal",
			pass: "visitor-password",
		},
	}

	// Viewer with Basic Auth can read state (initially 0 shareholders)
	resp, err := client.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatalf("get state failed: %v", err)
	}
	var initSnap store.Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&initSnap); err != nil {
		t.Fatalf("decode init state: %v", err)
	}
	_ = resp.Body.Close()
	if len(initSnap.State.Shareholders) != 0 {
		t.Fatalf("expected 0 initial shareholders, got %d", len(initSnap.State.Shareholders))
	}

	// Viewer cannot mutate
	resp, err = client.Post(ts.URL+"/api/actions/shareholder/create", "application/json", strings.NewReader(`{"name":"Partner 1"}`))
	if err != nil {
		t.Fatalf("post failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 in viewer mode, got %d", resp.StatusCode)
	}

	// Admin login
	resp, err = client.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"pin":"testpin2026"}`))
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid login, got %d", resp.StatusCode)
	}

	// Create shareholder via HTTP
	resp, err = client.Post(ts.URL+"/api/actions/shareholder/create", "application/json", strings.NewReader(`{"name":"Partner One"}`))
	if err != nil {
		t.Fatalf("create shareholder failed: %v", err)
	}
	var snap store.Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(snap.State.Shareholders) != 1 {
		t.Fatalf("unexpected create shareholder result: status=%d len=%d", resp.StatusCode, len(snap.State.Shareholders))
	}
	shID := snap.State.Shareholders[0].ID

	// Rename shareholder
	resp, err = client.Post(ts.URL+"/api/actions/shareholder/update", "application/json", strings.NewReader(`{"id":"`+shID+`","name":"Partner Renamed"}`))
	if err != nil {
		t.Fatalf("update shareholder failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on update shareholder, got %d", resp.StatusCode)
	}

	// Deposit into created shareholder
	depPayload := `{"target":"` + shID + `","date":"2026-12-01","amount":2500,"currency":"USD","note":"Init"}`
	resp, err = client.Post(ts.URL+"/api/actions/deposit", "application/json", strings.NewReader(depPayload))
	if err != nil {
		t.Fatalf("deposit failed: %v", err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || snap.State.Cash.USD != 2500 {
		t.Fatalf("unexpected deposit result: status=%d cash=%+v", resp.StatusCode, snap.State.Cash)
	}

	// Create and delete a project
	projPayload := `{"name":"Alpha Project","date":"2026-12-01","category":"Beteiligungen","mode":"CAPITAL","currency":"USD","horizon":"Mittel","risk":3,"capitalValue":1000,"source":"CASH"}`
	resp, err = client.Post(ts.URL+"/api/actions/project/create", "application/json", strings.NewReader(projPayload))
	if err != nil {
		t.Fatalf("create project failed: %v", err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode project snapshot: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(snap.State.Projects) != 1 {
		t.Fatalf("expected 1 project, got status=%d len=%d", resp.StatusCode, len(snap.State.Projects))
	}
	projID := snap.State.Projects[0].ID

	resp, err = client.Post(ts.URL+"/api/actions/project/delete", "application/json", strings.NewReader(`{"projectId":"`+projID+`"}`))
	if err != nil {
		t.Fatalf("delete project failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on delete project, got %d", resp.StatusCode)
	}

	// Public state endpoint never exposes secrets
	resp, err = client.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatalf("get state failed: %v", err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(buf.String(), "adminPin") || strings.Contains(buf.String(), "testpin2026") {
		t.Fatalf("state leaked secret fields: %s", buf.String())
	}

	// Reopening store in same DATA_DIR preserves persisted state
	st2, _, err := store.Open(dir, "testpin2026", "")
	if err != nil {
		t.Fatalf("reopen store failed: %v", err)
	}
	defer func() { _ = st2.Close() }()
	if st2.Snapshot().State.Cash.USD != 1500 {
		t.Fatalf("expected persisted cash 1500 after 2500 deposit - 1000 project buy, got %v", st2.Snapshot().State.Cash.USD)
	}
}
