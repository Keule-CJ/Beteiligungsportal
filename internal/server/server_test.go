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

func TestChangeBasicAuthUserAndPasswordPersists(t *testing.T) {
	ts, _, dir := setupTestServer(t)

	jar, _ := cookiejar.New(nil)
	transport := &basicAuthTransport{
		base: http.DefaultTransport,
		user: "portal",
		pass: "visitor-password",
	}
	client := &http.Client{
		Jar:       jar,
		Transport: transport,
	}

	// Viewer cannot change visitor password
	resp, err := client.Post(ts.URL+"/api/auth/user-password", "application/json", strings.NewReader(`{"currentPin":"testpin2026","username":"portal","newPassword":"new-visitor-pw"}`))
	if err != nil {
		t.Fatalf("post user-password as viewer failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 in viewer mode, got %d", resp.StatusCode)
	}

	// Login as admin
	resp, err = client.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"pin":"testpin2026"}`))
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on admin login, got %d", resp.StatusCode)
	}

	// Reject wrong admin PIN
	resp, err = client.Post(ts.URL+"/api/auth/user-password", "application/json", strings.NewReader(`{"currentPin":"wrongpin","username":"portal","newPassword":"new-visitor-pw"}`))
	if err != nil {
		t.Fatalf("post user-password wrong pin failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong currentPin, got %d", resp.StatusCode)
	}

	// Reject weak password and colon in username
	resp, err = client.Post(ts.URL+"/api/auth/user-password", "application/json", strings.NewReader(`{"currentPin":"testpin2026","username":"portal","newPassword":"123"}`))
	if err != nil {
		t.Fatalf("post weak password failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for weak password, got %d", resp.StatusCode)
	}
	resp, err = client.Post(ts.URL+"/api/auth/user-password", "application/json", strings.NewReader(`{"currentPin":"testpin2026","username":"bad:user","newPassword":"new-visitor-pw"}`))
	if err != nil {
		t.Fatalf("post bad username failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for colon in username, got %d", resp.StatusCode)
	}

	// Update visitor username and password
	resp, err = client.Post(ts.URL+"/api/auth/user-password", "application/json", strings.NewReader(`{"currentPin":"testpin2026","username":"guest","newPassword":"new-visitor-pw"}`))
	if err != nil {
		t.Fatalf("post user-password failed: %v", err)
	}
	var resBody struct {
		OK            bool   `json:"ok"`
		BasicAuthUser string `json:"basicAuthUser"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&resBody); err != nil {
		t.Fatalf("decode user-password response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !resBody.OK || resBody.BasicAuthUser != "guest" {
		t.Fatalf("unexpected user-password response: status=%d body=%+v", resp.StatusCode, resBody)
	}

	// Old Basic Auth credentials must immediately be rejected
	resp, err = client.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatalf("get with old basic auth failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with old basic auth password, got %d", resp.StatusCode)
	}

	// New Basic Auth credentials must succeed
	transport.user = "guest"
	transport.pass = "new-visitor-pw"
	resp, err = client.Get(ts.URL + "/api/auth/me")
	if err != nil {
		t.Fatalf("get /api/auth/me with new basic auth failed: %v", err)
	}
	var me struct {
		IsAdmin          bool   `json:"isAdmin"`
		BasicAuthEnabled bool   `json:"basicAuthEnabled"`
		BasicAuthUser    string `json:"basicAuthUser"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		t.Fatalf("decode /api/auth/me: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !me.IsAdmin || !me.BasicAuthEnabled || me.BasicAuthUser != "guest" {
		t.Fatalf("unexpected /api/auth/me after change: status=%d me=%+v", resp.StatusCode, me)
	}

	// Reopening store and server with original env/config preserves updated credentials
	st2, secret2, err := store.Open(dir, "testpin2026", "")
	if err != nil {
		t.Fatalf("reopen store failed: %v", err)
	}
	defer func() { _ = st2.Close() }()
	hub2 := sse.NewHub()
	defer hub2.CloseAll()
	srv2 := server.New(st2, auth.NewManager(secret2), hub2, server.BasicAuthConfig{
		Enabled:  true,
		Username: "portal",
		Password: "visitor-password",
	}, []byte("<html><body>Welldone</body></html>"))
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	oldClient := &http.Client{
		Transport: &basicAuthTransport{base: http.DefaultTransport, user: "portal", pass: "visitor-password"},
	}
	resp, err = oldClient.Get(ts2.URL + "/api/state")
	if err != nil {
		t.Fatalf("get ts2 with old creds failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on restarted server for old creds, got %d", resp.StatusCode)
	}

	newClient := &http.Client{
		Transport: &basicAuthTransport{base: http.DefaultTransport, user: "guest", pass: "new-visitor-pw"},
	}
	resp, err = newClient.Get(ts2.URL + "/api/state")
	if err != nil {
		t.Fatalf("get ts2 with new creds failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on restarted server for new creds, got %d", resp.StatusCode)
	}
}
