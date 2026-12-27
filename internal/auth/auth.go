// Package auth keeps the dashboard's user accounts: registration (with the
// user's consent, and an invite code when one is configured), sign-in with a
// username and password, sessions, and account deletion.
//
// Only what sign-in needs is stored: the username, a random salt, the
// PBKDF2-SHA256 hash of the password, and when the account was created and
// consent given. The file is written atomically with owner-only permissions.
// Passwords and session tokens are never written anywhere.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	DefaultIterations = 210_000 // PBKDF2-SHA256 work factor
	DefaultSessionTTL = 12 * time.Hour
	maxFailures       = 5           // failed sign-ins before a lockout
	lockout           = time.Minute // how long a lockout lasts
	maxUsers          = 500
	keyLen            = 32
)

var (
	ErrUsername    = errors.New("username must be 3–32 characters: letters, digits, '.', '_' or '-'")
	ErrPassword    = errors.New("password must be 8–128 characters")
	ErrTaken       = errors.New("that username is already taken")
	ErrInvite      = errors.New("invalid invite code")
	ErrConsent     = errors.New("consent is required to create an account")
	ErrCredentials = errors.New("wrong username or password")
	ErrThrottled   = errors.New("too many failed attempts; try again in a minute")
	ErrFull        = errors.New("no more accounts can be created")
)

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,31}$`)

type Config struct {
	Path       string        // users file
	InviteCode string        // required to register when not empty
	Iterations int           // PBKDF2 iterations (DefaultIterations if 0)
	SessionTTL time.Duration // DefaultSessionTTL if 0
}

type user struct {
	Username    string `json:"username"`
	Salt        string `json:"salt"` // hex
	Hash        string `json:"hash"` // hex PBKDF2-SHA256
	Iterations  int    `json:"iterations"`
	CreatedUnix int64  `json:"created"`
	ConsentUnix int64  `json:"consent"`
}

type session struct {
	username string
	expires  time.Time
}

type failures struct {
	count int
	until time.Time
}

type Service struct {
	cfg   Config
	dummy user // hashed against for unknown usernames, so timing does not reveal them

	mu       sync.Mutex
	users    map[string]*user
	sessions map[string]session
	fails    map[string]*failures
}

// New loads the users file (if it exists) and returns the service.
func New(cfg Config) (*Service, error) {
	if cfg.Iterations <= 0 {
		cfg.Iterations = DefaultIterations
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultSessionTTL
	}
	s := &Service{cfg: cfg, users: map[string]*user{}, sessions: map[string]session{}, fails: map[string]*failures{}}
	s.dummy = s.newUser("dummy", "not a real password", 0)
	b, err := os.ReadFile(cfg.Path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var list []*user
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("users file %s: %w", cfg.Path, err)
		}
		for _, u := range list {
			s.users[u.Username] = u
		}
	}
	return s, nil
}

// InviteRequired reports whether registration needs an invite code.
func (s *Service) InviteRequired() bool { return s.cfg.InviteCode != "" }

// Register creates an account and signs it in, returning a session token.
func (s *Service) Register(username, password, invite string, consent bool) (string, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	switch {
	case !usernameRE.MatchString(username):
		return "", ErrUsername
	case len(password) < 8 || len(password) > 128:
		return "", ErrPassword
	case !consent:
		return "", ErrConsent
	case s.InviteRequired() && subtle.ConstantTimeCompare([]byte(s.cfg.InviteCode), []byte(invite)) != 1:
		return "", ErrInvite
	}
	u := s.newUser(username, password, time.Now().Unix()) // slow: outside the lock
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.users[username]; taken {
		return "", ErrTaken
	}
	if len(s.users) >= maxUsers {
		return "", ErrFull
	}
	s.users[username] = &u
	if err := s.saveLocked(); err != nil {
		delete(s.users, username)
		return "", err
	}
	return s.newSessionLocked(username), nil
}

// Login checks a username and password and returns a session token. client
// identifies the caller (e.g. its IP address) for throttling.
func (s *Service) Login(username, password, client string) (string, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	key := username + "|" + client
	s.mu.Lock()
	if f := s.fails[key]; f != nil && time.Now().Before(f.until) {
		s.mu.Unlock()
		return "", ErrThrottled
	}
	u, ok := s.users[username]
	if !ok {
		u = &s.dummy
	}
	stored := *u
	s.mu.Unlock()

	match := verify(stored, password) && ok
	s.mu.Lock()
	defer s.mu.Unlock()
	if !match {
		f := s.fails[key]
		if f == nil {
			f = &failures{}
			s.fails[key] = f
		}
		if f.count++; f.count >= maxFailures {
			f.count, f.until = 0, time.Now().Add(lockout)
		}
		return "", ErrCredentials
	}
	delete(s.fails, key)
	return s.newSessionLocked(username), nil
}

// User returns the username of a valid session.
func (s *Service) User(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.sessions[token]
	if !ok {
		return "", false
	}
	if time.Now().After(ses.expires) {
		delete(s.sessions, token)
		return "", false
	}
	return ses.username, true
}

// Logout ends a session.
func (s *Service) Logout(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// Delete removes the account behind a session after re-checking its password,
// and ends all of its sessions.
func (s *Service) Delete(token, password string) error {
	username, ok := s.User(token)
	if !ok {
		return ErrCredentials
	}
	s.mu.Lock()
	u, ok := s.users[username]
	var stored user
	if ok {
		stored = *u
	}
	s.mu.Unlock()
	if !ok || !verify(stored, password) {
		return ErrCredentials
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.users, username)
	for t, ses := range s.sessions {
		if ses.username == username {
			delete(s.sessions, t)
		}
	}
	return s.saveLocked()
}

// Count is the number of accounts.
func (s *Service) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.users)
}

func (s *Service) newUser(username, password string, now int64) user {
	salt := make([]byte, 16)
	rand.Read(salt)
	return user{
		Username:    username,
		Salt:        hex.EncodeToString(salt),
		Hash:        hex.EncodeToString(derive(password, salt, s.cfg.Iterations)),
		Iterations:  s.cfg.Iterations,
		CreatedUnix: now,
		ConsentUnix: now,
	}
}

func derive(password string, salt []byte, iterations int) []byte {
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		panic(err) // only for invalid parameters, which are constants here
	}
	return key
}

func verify(u user, password string) bool {
	salt, err1 := hex.DecodeString(u.Salt)
	want, err2 := hex.DecodeString(u.Hash)
	if err1 != nil || err2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derive(password, salt, u.Iterations), want) == 1
}

func (s *Service) newSessionLocked(username string) string {
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	s.sessions[token] = session{username: username, expires: time.Now().Add(s.cfg.SessionTTL)}
	return token
}

// saveLocked writes the users file atomically, readable only by its owner.
func (s *Service) saveLocked() error {
	list := make([]*user, 0, len(s.users))
	for _, u := range s.users {
		list = append(list, u)
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.cfg.Path), 0o700); err != nil {
		return err
	}
	tmp := s.cfg.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.cfg.Path)
}
