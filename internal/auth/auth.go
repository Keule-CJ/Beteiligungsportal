package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	CookieName      = "welldone_session"
	SessionDuration = 7 * 24 * time.Hour
	pbkdf2Iter      = 100000
)

var (
	ErrInvalidPin = errors.New("invalid credentials")
	ErrWeakPin    = errors.New("pin must be at least 4 characters")
)

// HashPassword generates a salted iterated HMAC-SHA256 hash using Go stdlib only.
func HashPassword(pin string) (string, error) {
	if len(strings.TrimSpace(pin)) < 4 {
		return "", ErrWeakPin
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2SHA256([]byte(pin), salt, pbkdf2Iter, 32)
	return fmt.Sprintf("v1$%d$%s$%s", pbkdf2Iter, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPassword compares a plaintext PIN against a stored hash in constant time.
func VerifyPassword(pin, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "v1" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(parts[3])
	if err != nil {
		return false
	}
	actual := pbkdf2SHA256([]byte(pin), salt, iter, len(expected))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// pbkdf2SHA256 implements RFC 2898 PBKDF2-HMAC-SHA256 using crypto/hmac + crypto/sha256.
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := func(key, data []byte) []byte {
		m := hmac.New(sha256.New, key)
		m.Write(data)
		return m.Sum(nil)
	}
	hashLen := 32
	numBlocks := (keyLen + hashLen - 1) / hashLen
	var dk []byte
	for block := 1; block <= numBlocks; block++ {
		u := make([]byte, len(salt)+4)
		copy(u, salt)
		u[len(salt)] = byte(block >> 24)
		u[len(salt)+1] = byte(block >> 16)
		u[len(salt)+2] = byte(block >> 8)
		u[len(salt)+3] = byte(block)

		u = prf(password, u)
		t := make([]byte, len(u))
		copy(t, u)

		for i := 1; i < iter; i++ {
			u = prf(password, u)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// GenerateRandomHex generates n random bytes encoded as lowercase hex.
func GenerateRandomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Manager issues and verifies HMAC-SHA256 signed session cookies.
type Manager struct {
	secret []byte
}

func NewManager(secret string) *Manager {
	return &Manager{secret: []byte(secret)}
}

func (m *Manager) SignAdminToken(now time.Time) (string, error) {
	nonce, err := GenerateRandomHex(8)
	if err != nil {
		return "", err
	}
	exp := now.Add(SessionDuration).Unix()
	payload := fmt.Sprintf("admin|%d|%s", exp, nonce)
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	sig := m.computeSig(encoded)
	return encoded + "." + sig, nil
}

func (m *Manager) VerifyAdminToken(token string, now time.Time) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return false
	}
	expectedSig := m.computeSig(parts[0])
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	fields := strings.Split(string(raw), "|")
	if len(fields) != 3 || fields[0] != "admin" {
		return false
	}
	exp, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return false
	}
	return now.Unix() < exp
}

func (m *Manager) computeSig(encodedPayload string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(encodedPayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (m *Manager) IsAdminRequest(r *http.Request) bool {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return false
	}
	return m.VerifyAdminToken(c.Value, time.Now())
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (m *Manager) SetAdminCookie(w http.ResponseWriter, r *http.Request) error {
	tok, err := m.SignAdminToken(time.Now())
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    tok,
		Path:     "/",
		MaxAge:   int(SessionDuration.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
	return nil
}

func ClearAdminCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}
