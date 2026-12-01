package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"strings"

	"welldone/internal/auth"
	"welldone/internal/portfolio"
	"welldone/internal/sse"
	"welldone/internal/store"
)

type BasicAuthConfig struct {
	Enabled  bool
	Username string
	Password string
}

type Server struct {
	store           *store.Store
	authMgr         *auth.Manager
	hub             *sse.Hub
	basicAuth       BasicAuthConfig
	fxWebhookSecret string
	index           []byte
	mux             *http.ServeMux
}

func New(st *store.Store, authMgr *auth.Manager, hub *sse.Hub, basicAuth BasicAuthConfig, fxWebhookSecret string, indexHTML []byte) *Server {
	if basicAuth.Enabled {
		if err := st.SeedBasicAuth(basicAuth.Username, basicAuth.Password); err != nil {
			log.Printf("warn: seed basic auth failed: %v", err)
		}
	}
	s := &Server{
		store:           st,
		authMgr:         authMgr,
		hub:             hub,
		basicAuth:       basicAuth,
		fxWebhookSecret: strings.TrimSpace(fxWebhookSecret),
		index:           indexHTML,
		mux:             http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")

	if s.basicAuth.Enabled && r.URL.Path != "/healthz" && r.URL.Path != "/api/webhooks/fx-rate" {
		user, pass, ok := r.BasicAuth()
		if !ok || !s.store.VerifyBasicAuth(user, pass) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Welldone Portal", charset="UTF-8"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}

	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /", s.handleIndex)
	s.mux.HandleFunc("GET /healthz", s.handleHealth)

	s.mux.HandleFunc("GET /api/auth/me", s.handleAuthMe)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("POST /api/auth/pin", s.requireAdmin(s.handleAuthPin))
	s.mux.HandleFunc("POST /api/auth/user-password", s.requireAdmin(s.handleAuthUserPassword))

	s.mux.HandleFunc("GET /api/state", s.handleGetState)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)

	s.mux.HandleFunc("POST /api/webhooks/fx-rate", s.handleFXRateWebhook)

	s.mux.HandleFunc("POST /api/actions/fx-rate", s.requireAdmin(s.handleFXRate))
	s.mux.HandleFunc("POST /api/actions/deposit", s.requireAdmin(s.handleDeposit))
	s.mux.HandleFunc("POST /api/actions/withdraw", s.requireAdmin(s.handleWithdraw))
	s.mux.HandleFunc("POST /api/actions/expense", s.requireAdmin(s.handleExpense))
	s.mux.HandleFunc("POST /api/actions/expense/cancel", s.requireAdmin(s.handleCancelExpense))
	s.mux.HandleFunc("POST /api/actions/shareholder/create", s.requireAdmin(s.handleCreateShareholder))
	s.mux.HandleFunc("POST /api/actions/shareholder/update", s.requireAdmin(s.handleUpdateShareholder))
	s.mux.HandleFunc("POST /api/actions/shareholder/delete", s.requireAdmin(s.handleDeleteShareholder))
	s.mux.HandleFunc("POST /api/actions/project/create", s.requireAdmin(s.handleCreateProject))
	s.mux.HandleFunc("POST /api/actions/project/action", s.requireAdmin(s.handleProjectAction))
	s.mux.HandleFunc("POST /api/actions/project/delete", s.requireAdmin(s.handleDeleteProject))
	s.mux.HandleFunc("POST /api/actions/project/history/cancel", s.requireAdmin(s.handleCancelProjectHistory))
	s.mux.HandleFunc("POST /api/actions/checklist", s.requireAdmin(s.handleChecklist))
	s.mux.HandleFunc("POST /api/actions/import", s.requireAdmin(s.handleImport))
	s.mux.HandleFunc("POST /api/actions/clear-imported", s.requireAdmin(s.handleClearImported))
	s.mux.HandleFunc("POST /api/actions/export-mark", s.requireAdmin(s.handleExportMark))
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(s.index)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"isAdmin":          s.authMgr.IsAdminRequest(r),
		"basicAuthEnabled": s.basicAuth.Enabled,
		"basicAuthUser":    s.store.BasicAuthUsername(),
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pin      string `json:"pin"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, 64*1024, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültige Anfrage.")
		return
	}
	pin := body.Pin
	if pin == "" {
		pin = body.Password
	}
	ok, err := s.store.VerifyAdminPin(pin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Authentifizierung fehlgeschlagen.")
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "Falsches Admin-Passwort.")
		return
	}
	if err := s.authMgr.SetAdminCookie(w, r); err != nil {
		writeErr(w, http.StatusInternalServerError, "Sitzung konnte nicht erstellt werden.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"isAdmin": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	auth.ClearAdminCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"isAdmin": false})
}

func (s *Server) handleAuthPin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentPin string `json:"currentPin"`
		NewPin     string `json:"newPin"`
	}
	if err := decodeJSON(w, r, 64*1024, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültige Anfrage.")
		return
	}
	newPin := strings.TrimSpace(body.NewPin)
	if len(newPin) < 4 {
		writeErr(w, http.StatusBadRequest, "Neues Passwort muss mindestens 4 Zeichen haben.")
		return
	}
	err := s.store.ChangeAdminPin(body.CurrentPin, newPin)
	if errors.Is(err, auth.ErrInvalidPin) {
		writeErr(w, http.StatusUnauthorized, "Falsches aktuelles Admin-Passwort.")
		return
	}
	if errors.Is(err, auth.ErrWeakPin) {
		writeErr(w, http.StatusBadRequest, "Neues Passwort muss mindestens 4 Zeichen haben.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Passwort konnte nicht gespeichert werden.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthUserPassword(w http.ResponseWriter, r *http.Request) {
	if !s.basicAuth.Enabled {
		writeErr(w, http.StatusBadRequest, "Besucher-Passwortschutz (Basic Auth) ist deaktiviert.")
		return
	}
	var body struct {
		CurrentPin  string `json:"currentPin"`
		Username    string `json:"username"`
		NewPassword string `json:"newPassword"`
	}
	if err := decodeJSON(w, r, 64*1024, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültige Anfrage.")
		return
	}
	newPass := strings.TrimSpace(body.NewPassword)
	if len(newPass) < 4 {
		writeErr(w, http.StatusBadRequest, "Neues Passwort muss mindestens 4 Zeichen haben.")
		return
	}
	username := strings.TrimSpace(body.Username)
	if strings.ContainsAny(username, ":\r\n\x00") {
		writeErr(w, http.StatusBadRequest, "Benutzername darf keinen Doppelpunkt enthalten.")
		return
	}
	err := s.store.ChangeBasicAuth(body.CurrentPin, username, newPass)
	if errors.Is(err, auth.ErrInvalidPin) {
		writeErr(w, http.StatusUnauthorized, "Falsches aktuelles Admin-Passwort.")
		return
	}
	if errors.Is(err, auth.ErrWeakPin) {
		writeErr(w, http.StatusBadRequest, "Neues Passwort muss mindestens 4 Zeichen haben.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Besucher-Passwort konnte nicht gespeichert werden.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"basicAuthUser": s.store.BasicAuthUsername(),
	})
}

func (s *Server) handleGetState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Snapshot())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.hub.ServeSSE(w, r, s.store.Snapshot())
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authMgr.IsAdminRequest(r) {
			writeErr(w, http.StatusUnauthorized, "Admin-Modus erforderlich. Bitte erneut anmelden.")
			return
		}
		next(w, r)
	}
}

func (s *Server) mutateAndBroadcast(w http.ResponseWriter, action string, fn func(*portfolio.State) error) {
	snap, err := s.store.Mutate(action, fn)
	if err != nil {
		switch {
		case errors.Is(err, portfolio.ErrInvalidInput), errors.Is(err, portfolio.ErrInsufficientCash):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, portfolio.ErrNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, portfolio.ErrAlreadyCancelled):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, "Speichern fehlgeschlagen.")
		}
		return
	}
	s.hub.Broadcast(snap)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleFXRate(w http.ResponseWriter, r *http.Request) {
	var req portfolio.FXRateReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "fx-rate", func(st *portfolio.State) error {
		return portfolio.ApplyFXRate(st, req)
	})
}

func extractWebhookSecret(r *http.Request) string {
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
		if tok := strings.TrimSpace(authHdr[7:]); tok != "" {
			return tok
		}
	}
	return strings.TrimSpace(r.Header.Get("X-Webhook-Secret"))
}

func (s *Server) handleFXRateWebhook(w http.ResponseWriter, r *http.Request) {
	if s.fxWebhookSecret == "" {
		writeErr(w, http.StatusServiceUnavailable, "FX-Webhook ist nicht konfiguriert.")
		return
	}
	provided := extractWebhookSecret(r)
	if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(s.fxWebhookSecret)) != 1 {
		writeErr(w, http.StatusUnauthorized, "Ungültiges Webhook-Secret.")
		return
	}

	var req portfolio.FXRateReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	if math.IsNaN(req.EurToUsd) || math.IsInf(req.EurToUsd, 0) || req.EurToUsd < 0.1 || req.EurToUsd > 10.0 {
		writeErr(w, http.StatusBadRequest, "Wechselkurs muss zwischen 0.1 und 10.0 liegen.")
		return
	}

	snap, err := s.store.Mutate("fx-webhook", func(st *portfolio.State) error {
		if math.Abs(st.Meta.EurToUsd-req.EurToUsd) < 1e-9 {
			return store.ErrNoChange
		}
		prevUnsaved := st.Meta.UnsavedChanges
		if err := portfolio.ApplyFXRate(st, req); err != nil {
			return err
		}
		st.Meta.UnsavedChanges = prevUnsaved
		return nil
	})
	if errors.Is(err, store.ErrNoChange) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"changed":  false,
			"rev":      snap.Rev,
			"eurToUsd": snap.State.Meta.EurToUsd,
		})
		return
	}
	if err != nil {
		if errors.Is(err, portfolio.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "Speichern fehlgeschlagen.")
		return
	}

	s.hub.Broadcast(snap)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"changed":  true,
		"rev":      snap.Rev,
		"eurToUsd": snap.State.Meta.EurToUsd,
	})
}

func (s *Server) handleDeposit(w http.ResponseWriter, r *http.Request) {
	var req portfolio.DepositReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "deposit", func(st *portfolio.State) error {
		return portfolio.ApplyDeposit(st, req)
	})
}

func (s *Server) handleWithdraw(w http.ResponseWriter, r *http.Request) {
	var req portfolio.WithdrawReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "withdraw", func(st *portfolio.State) error {
		return portfolio.ApplyWithdraw(st, req)
	})
}

func (s *Server) handleExpense(w http.ResponseWriter, r *http.Request) {
	var req portfolio.ExpenseReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "expense", func(st *portfolio.State) error {
		return portfolio.ApplyExpense(st, req)
	})
}

func (s *Server) handleCancelExpense(w http.ResponseWriter, r *http.Request) {
	var req portfolio.CancelExpenseReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "expense-cancel", func(st *portfolio.State) error {
		return portfolio.ApplyCancelExpense(st, req)
	})
}

func (s *Server) handleCreateShareholder(w http.ResponseWriter, r *http.Request) {
	var req portfolio.CreateShareholderReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "shareholder-create", func(st *portfolio.State) error {
		return portfolio.ApplyCreateShareholder(st, req)
	})
}

func (s *Server) handleUpdateShareholder(w http.ResponseWriter, r *http.Request) {
	var req portfolio.UpdateShareholderReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "shareholder-update", func(st *portfolio.State) error {
		return portfolio.ApplyUpdateShareholder(st, req)
	})
}

func (s *Server) handleDeleteShareholder(w http.ResponseWriter, r *http.Request) {
	var req portfolio.DeleteShareholderReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "shareholder-delete", func(st *portfolio.State) error {
		return portfolio.ApplyDeleteShareholder(st, req)
	})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req portfolio.CreateProjectReq
	if err := decodeJSON(w, r, 128*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "project-create", func(st *portfolio.State) error {
		return portfolio.ApplyCreateProject(st, req)
	})
}

func (s *Server) handleProjectAction(w http.ResponseWriter, r *http.Request) {
	var req portfolio.ProjectActionReq
	if err := decodeJSON(w, r, 128*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "project-action", func(st *portfolio.State) error {
		return portfolio.ApplyProjectAction(st, req)
	})
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	var req portfolio.DeleteProjectReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "project-delete", func(st *portfolio.State) error {
		return portfolio.ApplyDeleteProject(st, req)
	})
}

func (s *Server) handleCancelProjectHistory(w http.ResponseWriter, r *http.Request) {
	var req portfolio.CancelProjectHistoryReq
	if err := decodeJSON(w, r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "project-history-cancel", func(st *portfolio.State) error {
		return portfolio.ApplyCancelProjectHistory(st, req)
	})
}

func (s *Server) handleChecklist(w http.ResponseWriter, r *http.Request) {
	var req portfolio.ChecklistReq
	if err := decodeJSON(w, r, 128*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON.")
		return
	}
	s.mutateAndBroadcast(w, "checklist", func(st *portfolio.State) error {
		return portfolio.ApplyChecklist(st, req)
	})
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Datei zu groß oder nicht lesbar.")
		return
	}

	var wrapper struct {
		Data *portfolio.State `json:"data"`
	}
	var candidate portfolio.State
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Data != nil {
		candidate = *wrapper.Data
	} else if err := json.Unmarshal(raw, &candidate); err != nil {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON-Format.")
		return
	}

	if len(candidate.Projects) == 0 && len(candidate.Shareholders) == 0 && len(candidate.Journal) == 0 {
		writeErr(w, http.StatusBadRequest, "Ungültiges JSON-Backup: keine Portfoliodaten gefunden.")
		return
	}

	s.mutateAndBroadcast(w, "import", func(st *portfolio.State) error {
		*st = portfolio.NormalizeState(candidate, true)
		return nil
	})
}

func (s *Server) handleClearImported(w http.ResponseWriter, _ *http.Request) {
	s.mutateAndBroadcast(w, "clear-imported", func(st *portfolio.State) error {
		*st = portfolio.NewCleanState()
		return nil
	})
}

func (s *Server) handleExportMark(w http.ResponseWriter, _ *http.Request) {
	s.mutateAndBroadcast(w, "export-mark", func(st *portfolio.State) error {
		st.Meta.UnsavedChanges = 0
		return nil
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
