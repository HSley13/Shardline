package auth

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func newService(t *testing.T, invite string) *Service {
	t.Helper()
	s, err := New(Config{Path: filepath.Join(t.TempDir(), "data", "users.json"), InviteCode: invite, Iterations: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRegisterLoginLogout(t *testing.T) {
	s := newService(t, "")
	tok, err := s.Register("Alice", "correct horse", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := s.User(tok); !ok || u != "alice" {
		t.Fatalf("session user = %q %v; usernames are stored lower-case", u, ok)
	}
	s.Logout(tok)
	if _, ok := s.User(tok); ok {
		t.Fatal("session should end at logout")
	}
	tok, err = s.Login("alice", "correct horse", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.User(tok); !ok {
		t.Fatal("login should give a valid session")
	}
}

func TestRegistrationRules(t *testing.T) {
	s := newService(t, "letmein")
	cases := []struct {
		user, pass, invite string
		consent            bool
		want               error
	}{
		{"ab", "password1", "letmein", true, ErrUsername},
		{"bad name", "password1", "letmein", true, ErrUsername},
		{"bob", "short", "letmein", true, ErrPassword},
		{"bob", "password1", "letmein", false, ErrConsent},
		{"bob", "password1", "wrong", true, ErrInvite},
	}
	for _, c := range cases {
		if _, err := s.Register(c.user, c.pass, c.invite, c.consent); !errors.Is(err, c.want) {
			t.Errorf("Register(%q, %q, %q, %v) = %v, want %v", c.user, c.pass, c.invite, c.consent, err, c.want)
		}
	}
	if _, err := s.Register("bob", "password1", "letmein", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Register("BOB", "password2", "letmein", true); !errors.Is(err, ErrTaken) {
		t.Fatalf("duplicate username: %v, want ErrTaken", err)
	}
}

func TestWrongPasswordsAreThrottled(t *testing.T) {
	s := newService(t, "")
	s.Register("carol", "the right one", "", true)
	for i := range maxFailures {
		if _, err := s.Login("carol", "nope", "ip"); !errors.Is(err, ErrCredentials) {
			t.Fatalf("attempt %d: %v, want ErrCredentials", i, err)
		}
	}
	if _, err := s.Login("carol", "the right one", "ip"); !errors.Is(err, ErrThrottled) {
		t.Fatalf("after %d failures even the right password must wait: %v", maxFailures, err)
	}
	// Another client is not locked out by someone else's failures.
	if _, err := s.Login("carol", "the right one", "other-ip"); err != nil {
		t.Fatal(err)
	}
	// An unknown user gets the same answer as a wrong password.
	if _, err := s.Login("nobody", "whatever", "ip2"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("unknown user: %v, want ErrCredentials", err)
	}
}

func TestFileStoresOnlyHashesAndSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "users.json")
	s, _ := New(Config{Path: path, Iterations: 1000})
	tok, _ := s.Register("dave", "super secret pw", "", true)

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "super secret pw") || strings.Contains(string(b), tok) {
		t.Fatal("the users file must not contain passwords or session tokens")
	}
	// Windows has no Unix permission bits to check.
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("users file mode %v, want 0600", st.Mode().Perm())
	}

	s2, err := New(Config{Path: path, Iterations: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Login("dave", "super secret pw", "ip"); err != nil {
		t.Fatalf("accounts should survive a restart: %v", err)
	}
	if _, ok := s2.User(tok); ok {
		t.Fatal("sessions live in memory only; a restart ends them")
	}
}

func TestDeleteAccount(t *testing.T) {
	s := newService(t, "")
	tok, _ := s.Register("erin", "password123", "", true)
	other, _ := s.Login("erin", "password123", "ip")
	if err := s.Delete(tok, "wrong password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("delete with a wrong password: %v", err)
	}
	if err := s.Delete(tok, "password123"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.User(other); ok {
		t.Fatal("deleting an account ends all of its sessions")
	}
	if _, err := s.Login("erin", "password123", "ip"); !errors.Is(err, ErrCredentials) {
		t.Fatal("a deleted account cannot sign in")
	}
	if s.Count() != 0 {
		t.Fatalf("count = %d, want 0", s.Count())
	}
}
