package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"welldone/internal/auth"
	"welldone/internal/portfolio"
)

// Store manages SQLite persistence in DATA_DIR/welldone.db (WAL mode)
// and synchronizes all portfolio mutations under an in-process mutex.
type Store struct {
	mu    sync.Mutex
	db    *sql.DB
	rev   int64
	state portfolio.State

	basicMu       sync.RWMutex
	basicUser     string
	basicPassHash string
	basicCacheKey []byte
	basicValidTag []byte
	basicTagReady bool
}

func Open(dataDir, initialPin, envSessionSecret string) (*Store, string, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, "", fmt.Errorf("create data dir: %w", err)
	}
	dbPath := filepath.Join(dataDir, "welldone.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, "", fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection prevents SQLITE_BUSY under concurrent writes.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, "", fmt.Errorf("exec %s: %w", p, err)
		}
	}

	schema := `
	CREATE TABLE IF NOT EXISTS settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS portfolio_state (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		rev INTEGER NOT NULL,
		state_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS state_snapshots (
		rev INTEGER PRIMARY KEY,
		action TEXT NOT NULL,
		state_json TEXT NOT NULL,
		created_at TEXT NOT NULL
	);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, "", fmt.Errorf("init schema: %w", err)
	}

	st := &Store{db: db}

	// Ensure admin PIN hash is seeded if not yet present in /data.
	if _, err := st.getSetting("admin_pin_hash"); errors.Is(err, sql.ErrNoRows) {
		seedPin := initialPin
		if seedPin == "" {
			seedPin = "welldone2026"
		}
		hash, err := auth.HashPassword(seedPin)
		if err != nil {
			_ = db.Close()
			return nil, "", fmt.Errorf("hash initial pin: %w", err)
		}
		if err := st.setSetting("admin_pin_hash", hash); err != nil {
			_ = db.Close()
			return nil, "", err
		}
	} else if err != nil {
		_ = db.Close()
		return nil, "", err
	}

	// Load or generate and persist SESSION_SECRET in /data so sessions survive restarts.
	sessionSecret := envSessionSecret
	if sessionSecret == "" {
		existing, err := st.getSetting("session_secret")
		if errors.Is(err, sql.ErrNoRows) {
			gen, err := auth.GenerateRandomHex(32)
			if err != nil {
				_ = db.Close()
				return nil, "", err
			}
			if err := st.setSetting("session_secret", gen); err != nil {
				_ = db.Close()
				return nil, "", err
			}
			sessionSecret = gen
		} else if err != nil {
			_ = db.Close()
			return nil, "", err
		} else {
			sessionSecret = existing
		}
	}

	// Load or initialize portfolio_state with clean zero-demo state.
	var rev int64
	var rawJSON string
	err = db.QueryRow(`SELECT rev, state_json FROM portfolio_state WHERE id = 1`).Scan(&rev, &rawJSON)
	if errors.Is(err, sql.ErrNoRows) {
		initState := portfolio.NewCleanState()
		b, err := json.Marshal(initState)
		if err != nil {
			_ = db.Close()
			return nil, "", err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := db.Exec(
			`INSERT INTO portfolio_state (id, rev, state_json, updated_at) VALUES (1, 1, ?, ?)`,
			string(b), now,
		); err != nil {
			_ = db.Close()
			return nil, "", err
		}
		if _, err := db.Exec(
			`INSERT INTO state_snapshots (rev, action, state_json, created_at) VALUES (1, 'init', ?, ?)`,
			string(b), now,
		); err != nil {
			_ = db.Close()
			return nil, "", err
		}
		st.rev = 1
		st.state = initState
	} else if err != nil {
		_ = db.Close()
		return nil, "", fmt.Errorf("load portfolio state: %w", err)
	} else {
		var loaded portfolio.State
		if err := json.Unmarshal([]byte(rawJSON), &loaded); err != nil {
			_ = db.Close()
			return nil, "", fmt.Errorf("unmarshal portfolio state: %w", err)
		}
		st.rev = rev
		st.state = portfolio.NormalizeState(loaded, false)
	}

	return st, sessionSecret, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *Store) getSetting(key string) (string, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	return val, err
}

func (s *Store) setSetting(key, val string) error {
	_, err := s.db.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, val,
	)
	return err
}

func (s *Store) VerifyAdminPin(pin string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash, err := s.getSetting("admin_pin_hash")
	if err != nil {
		return false, err
	}
	return auth.VerifyPassword(pin, hash), nil
}

func (s *Store) ChangeAdminPin(currentPin, newPin string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash, err := s.getSetting("admin_pin_hash")
	if err != nil {
		return err
	}
	if !auth.VerifyPassword(currentPin, hash) {
		return auth.ErrInvalidPin
	}
	newHash, err := auth.HashPassword(newPin)
	if err != nil {
		return err
	}
	return s.setSetting("admin_pin_hash", newHash)
}

// SeedBasicAuth ensures visitor Basic Auth credentials are stored in SQLite (seeded once
// from env/default if not already present) and loads them into memory.
func (s *Store) SeedBasicAuth(defaultUser, defaultPass string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	user := strings.TrimSpace(defaultUser)
	if user == "" {
		user = "welldone"
	}
	pass := defaultPass
	if strings.TrimSpace(pass) == "" {
		pass = "welldone2026"
	}

	storedUser, err := s.getSetting("basic_auth_user")
	if errors.Is(err, sql.ErrNoRows) {
		if err := s.setSetting("basic_auth_user", user); err != nil {
			return err
		}
		storedUser = user
	} else if err != nil {
		return err
	}

	storedHash, err := s.getSetting("basic_auth_pass_hash")
	if errors.Is(err, sql.ErrNoRows) {
		hash, err := auth.HashPassword(pass)
		if err != nil {
			return fmt.Errorf("hash initial basic auth password: %w", err)
		}
		if err := s.setSetting("basic_auth_pass_hash", hash); err != nil {
			return err
		}
		storedHash = hash
	} else if err != nil {
		return err
	}

	s.basicMu.Lock()
	defer s.basicMu.Unlock()
	if len(s.basicCacheKey) == 0 {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return err
		}
		s.basicCacheKey = key
	}
	s.basicUser = storedUser
	s.basicPassHash = storedHash
	s.basicValidTag = nil
	s.basicTagReady = false
	return nil
}

func (s *Store) BasicAuthUsername() string {
	s.basicMu.RLock()
	defer s.basicMu.RUnlock()
	return s.basicUser
}

// VerifyBasicAuth verifies visitor Basic Auth credentials against the persisted hash,
// caching an ephemeral HMAC verifier after the first successful PBKDF2 verification.
func (s *Store) VerifyBasicAuth(user, pass string) bool {
	s.basicMu.RLock()
	if s.basicTagReady {
		tag := computeBasicTag(s.basicCacheKey, user, pass)
		ok := subtle.ConstantTimeCompare(tag, s.basicValidTag) == 1
		s.basicMu.RUnlock()
		return ok
	}
	s.basicMu.RUnlock()

	s.basicMu.Lock()
	defer s.basicMu.Unlock()
	if s.basicTagReady {
		tag := computeBasicTag(s.basicCacheKey, user, pass)
		return subtle.ConstantTimeCompare(tag, s.basicValidTag) == 1
	}
	userMatch := subtle.ConstantTimeCompare([]byte(user), []byte(s.basicUser)) == 1
	passMatch := auth.VerifyPassword(pass, s.basicPassHash)
	if userMatch && passMatch {
		s.basicValidTag = computeBasicTag(s.basicCacheKey, user, pass)
		s.basicTagReady = true
		return true
	}
	return false
}

// ChangeBasicAuth verifies currentAdminPin, updates visitor Basic Auth credentials in SQLite,
// and immediately activates them in memory.
func (s *Store) ChangeBasicAuth(currentAdminPin, newUser, newPassword string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	adminHash, err := s.getSetting("admin_pin_hash")
	if err != nil {
		return err
	}
	if !auth.VerifyPassword(currentAdminPin, adminHash) {
		return auth.ErrInvalidPin
	}

	newHash, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}

	s.basicMu.RLock()
	targetUser := s.basicUser
	s.basicMu.RUnlock()
	if trimmed := strings.TrimSpace(newUser); trimmed != "" {
		targetUser = trimmed
	}
	if targetUser == "" {
		targetUser = "welldone"
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, kv := range [][2]string{
		{"basic_auth_user", targetUser},
		{"basic_auth_pass_hash", newHash},
	} {
		if _, err := tx.Exec(
			`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			kv[0], kv[1],
		); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.basicMu.Lock()
	defer s.basicMu.Unlock()
	if len(s.basicCacheKey) == 0 {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err == nil {
			s.basicCacheKey = key
		}
	}
	s.basicUser = targetUser
	s.basicPassHash = newHash
	if len(s.basicCacheKey) > 0 {
		s.basicValidTag = computeBasicTag(s.basicCacheKey, targetUser, newPassword)
		s.basicTagReady = true
	} else {
		s.basicValidTag = nil
		s.basicTagReady = false
	}
	return nil
}

func computeBasicTag(key []byte, user, pass string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(user))
	mac.Write([]byte{0})
	mac.Write([]byte(pass))
	return mac.Sum(nil)
}

var ErrNoChange = errors.New("no state change")

type Snapshot struct {
	Rev   int64           `json:"rev"`
	State portfolio.State `json:"state"`
}

func (s *Store) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{
		Rev:   s.rev,
		State: cloneState(s.state),
	}
}

// Mutate runs fn atomically against a copy of the latest state under the mutex,
// persists the new state + snapshot in SQLite inside a transaction, and returns the new Snapshot.
func (s *Store) Mutate(action string, fn func(*portfolio.State) error) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	candidate := cloneState(s.state)
	if err := fn(&candidate); err != nil {
		if errors.Is(err, ErrNoChange) {
			return Snapshot{
				Rev:   s.rev,
				State: cloneState(s.state),
			}, ErrNoChange
		}
		return Snapshot{}, err
	}
	candidate = portfolio.NormalizeState(candidate, false)

	b, err := json.Marshal(candidate)
	if err != nil {
		return Snapshot{}, err
	}

	nextRev := s.rev + 1
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return Snapshot{}, err
	}
	if _, err := tx.Exec(
		`UPDATE portfolio_state SET rev = ?, state_json = ?, updated_at = ? WHERE id = 1`,
		nextRev, string(b), now,
	); err != nil {
		_ = tx.Rollback()
		return Snapshot{}, err
	}
	if _, err := tx.Exec(
		`INSERT INTO state_snapshots (rev, action, state_json, created_at) VALUES (?, ?, ?, ?)`,
		nextRev, action, string(b), now,
	); err != nil {
		_ = tx.Rollback()
		return Snapshot{}, err
	}
	if err := tx.Commit(); err != nil {
		return Snapshot{}, err
	}

	s.rev = nextRev
	s.state = candidate
	return Snapshot{
		Rev:   nextRev,
		State: cloneState(candidate),
	}, nil
}

func cloneState(st portfolio.State) portfolio.State {
	b, _ := json.Marshal(st)
	var out portfolio.State
	_ = json.Unmarshal(b, &out)
	return out
}
