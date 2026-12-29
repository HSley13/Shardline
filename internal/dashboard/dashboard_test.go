package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/auth"
	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
)

type fakeSource struct {
	sent                  []string
	adaptive              bool
	resets                int
	dir                   string
	lifecycle             []string
	touches               int
	images                [][]byte
	stealing, stealingSet bool
}

func (f *fakeSource) State() *pb.ClusterState {
	return &pb.ClusterState{PlanEpoch: 3, Adaptive: true, JobsCompleted: 7, Workers: []*pb.WorkerInfo{{WorkerId: 1, Name: "fast", AssignedRatio: 1}}}
}
func (f *fakeSource) Events(int) []eventlog.Event {
	return []eventlog.Event{{Type: eventlog.Reshard, Epoch: 3, Details: "reason=DRIFT"}}
}
func (f *fakeSource) Jobs(int) []eventlog.Job { return nil }
func (f *fakeSource) History() []eventlog.Sample {
	return []eventlog.Sample{{UnixMs: 1, ItemsPerS: map[string]float64{"fast": 2000}}}
}
func (f *fakeSource) ControlWorker(name string, ctl *pb.WorkerControl) error {
	if name != "fast" {
		return status.Error(codes.NotFound, "no such worker")
	}
	f.sent = append(f.sent, ctl.Action.String())
	return nil
}
func (f *fakeSource) SetAdaptive(on bool) { f.adaptive = on }
func (f *fakeSource) SetStealing(on bool) { f.stealing = on; f.stealingSet = true }
func (f *fakeSource) Reset()              { f.resets++ }
func (f *fakeSource) ResultsDir() string  { return f.dir }
func (f *fakeSource) Start() error        { f.lifecycle = append(f.lifecycle, "start"); return nil }
func (f *fakeSource) Standby(string)      { f.lifecycle = append(f.lifecycle, "standby") }
func (f *fakeSource) Touch()              { f.touches++ }
func (f *fakeSource) Digits() any         { return map[string]int{"jobId": 7} }
func (f *fakeSource) ClassifyImage(_ context.Context, img []byte) (any, error) {
	f.images = append(f.images, img)
	return []map[string]any{{"worker": "fast", "digit": 3}}, nil
}

type env struct {
	t   *testing.T
	srv *httptest.Server
	src *fakeSource
}

func newEnv(t *testing.T, invite string) *env {
	t.Helper()
	users, err := auth.New(auth.Config{Path: filepath.Join(t.TempDir(), "users.json"), InviteCode: invite, Iterations: 1000})
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{dir: t.TempDir()}
	srv := httptest.NewServer(Handler(src, Options{Auth: users}))
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, src: src}
}

// client returns an HTTP client with its own cookie jar (a browser).
func (e *env) client() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func (e *env) post(c *http.Client, path, body string) (int, string) {
	e.t.Helper()
	res, err := c.Post(e.srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (e *env) get(c *http.Client, path string) (int, string) {
	e.t.Helper()
	res, err := c.Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// signedIn registers a fresh user and returns its browser.
func (e *env) signedIn() *http.Client {
	e.t.Helper()
	c := e.client()
	if code, body := e.post(c, "/api/register", `{"username":"prof","password":"correct horse","consent":true}`); code != 200 {
		e.t.Fatalf("register: %d %s", code, body)
	}
	return c
}

func TestPublicAndProtectedRoutes(t *testing.T) {
	e := newEnv(t, "")
	c := e.client()
	if code, _ := e.get(c, "/"); code != 200 {
		t.Fatalf("GET / = %d", code)
	}
	code, body := e.get(c, "/healthz")
	if code != 200 || !strings.Contains(body, `"jobsCompleted":7`) {
		t.Fatalf("healthz = %d %s", code, body)
	}
	for _, p := range []string{"/api/state", "/events", "/api/download/events.csv", "/api/digits"} {
		if code, _ := e.get(c, p); code != http.StatusUnauthorized {
			t.Errorf("GET %s without signing in = %d, want 401", p, code)
		}
	}
	for _, p := range []string{"/api/control", "/api/scenario", "/api/mode", "/api/reset", "/api/cluster", "/api/account/delete", "/api/classify"} {
		if code, _ := e.post(c, p, `{}`); code != http.StatusUnauthorized {
			t.Errorf("POST %s without signing in = %d, want 401", p, code)
		}
	}
	if len(e.src.sent)+e.src.resets+len(e.src.lifecycle) != 0 {
		t.Fatal("no action may reach the cluster without a signed-in user")
	}
}

func TestAccountLifecycle(t *testing.T) {
	e := newEnv(t, "")
	c := e.client()
	if code, body := e.get(c, "/api/me"); code != http.StatusUnauthorized || !strings.Contains(body, `"inviteRequired":false`) {
		t.Fatalf("me before sign-in = %d %s", code, body)
	}
	if code, _ := e.post(c, "/api/register", `{"username":"prof","password":"correct horse","consent":false}`); code != http.StatusBadRequest {
		t.Fatalf("register without consent = %d, want 400", code)
	}
	c = e.signedIn()
	if code, body := e.get(c, "/api/me"); code != 200 || !strings.Contains(body, `"user":"prof"`) {
		t.Fatalf("me after register = %d %s", code, body)
	}
	if code, body := e.get(c, "/api/state"); code != 200 || !strings.Contains(body, `"user":"prof"`) {
		t.Fatalf("state when signed in = %d %s", code, body)
	}
	e.post(c, "/api/logout", `{}`)
	if code, _ := e.get(c, "/api/state"); code != http.StatusUnauthorized {
		t.Fatal("state after logout should need a sign-in again")
	}
	if code, _ := e.post(c, "/api/login", `{"username":"prof","password":"wrong"}`); code != http.StatusUnauthorized {
		t.Fatalf("login with a wrong password = %d", code)
	}
	if code, _ := e.post(c, "/api/login", `{"username":"PROF","password":"correct horse"}`); code != 200 {
		t.Fatalf("login = %d", code)
	}
	if code, _ := e.post(c, "/api/account/delete", `{"password":"nope"}`); code != http.StatusForbidden {
		t.Fatal("deleting needs the right password")
	}
	if code, _ := e.post(c, "/api/account/delete", `{"password":"correct horse"}`); code != http.StatusNoContent {
		t.Fatal("delete account failed")
	}
	if code, _ := e.post(e.client(), "/api/login", `{"username":"prof","password":"correct horse"}`); code != http.StatusUnauthorized {
		t.Fatal("a deleted account cannot sign in")
	}
}

func TestInviteCode(t *testing.T) {
	e := newEnv(t, "letmein")
	c := e.client()
	if _, body := e.get(c, "/api/me"); !strings.Contains(body, `"inviteRequired":true`) {
		t.Fatalf("me should announce the invite requirement: %s", body)
	}
	if code, _ := e.post(c, "/api/register", `{"username":"prof","password":"correct horse","consent":true,"invite":"nope"}`); code != http.StatusForbidden {
		t.Fatalf("wrong invite = %d, want 403", code)
	}
	if code, _ := e.post(c, "/api/register", `{"username":"prof","password":"correct horse","consent":true,"invite":"letmein"}`); code != 200 {
		t.Fatalf("right invite = %d", code)
	}
}

func TestSessionCookieFlags(t *testing.T) {
	e := newEnv(t, "")
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/register", strings.NewReader(`{"username":"prof","password":"correct horse","consent":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https") // as behind the Cloudflare tunnel
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cookie := res.Header.Get("Set-Cookie")
	for _, flag := range []string{"HttpOnly", "Secure", "SameSite=Strict"} {
		if !strings.Contains(cookie, flag) {
			t.Errorf("session cookie lacks %s: %s", flag, cookie)
		}
	}
}

func TestEventStreamSendsSnapshots(t *testing.T) {
	e := newEnv(t, "")
	c := e.signedIn()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/events", nil)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	got := 0
	for sc.Scan() && got < 2 {
		if line := sc.Text(); strings.HasPrefix(line, "data: {") {
			var s struct {
				User  string
				State struct{ PlanEpoch string }
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &s); err != nil || s.User != "prof" || s.State.PlanEpoch != "3" {
				t.Fatalf("snapshot = %+v (%v)", s, err)
			}
			got++
		}
	}
	if got < 2 {
		t.Fatalf("received %d snapshots, want 2", got)
	}
	if e.src.touches == 0 {
		t.Fatal("a viewer on the stream should count as watching")
	}
}

func TestControl(t *testing.T) {
	e := newEnv(t, "")
	c := e.signedIn()
	cases := []struct {
		name, body string
		want       int
	}{
		{"unknown action", `{"worker":"fast","action":"EXPLODE"}`, http.StatusBadRequest},
		{"slow without factor", `{"worker":"fast","action":"SLOW"}`, http.StatusBadRequest},
		{"fast without factor", `{"worker":"fast","action":"FAST"}`, http.StatusBadRequest},
		{"unknown worker", `{"worker":"ghost","action":"HEAL"}`, http.StatusNotFound},
		{"ok", `{"worker":"fast","action":"SLOW","factor":3}`, http.StatusNoContent},
		{"fast ok", `{"worker":"fast","action":"FAST","factor":2}`, http.StatusNoContent},
	}
	for _, tc := range cases {
		if code, _ := e.post(c, "/api/control", tc.body); code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, code, tc.want)
		}
	}
	res, err := c.Post(e.srv.URL+"/api/control", "application/x-www-form-urlencoded", strings.NewReader("worker=fast"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d, want 415", res.StatusCode)
	}
	if len(e.src.sent) != 2 || e.src.sent[0] != "SLOW" || e.src.sent[1] != "FAST" {
		t.Fatalf("actions reaching the source: %v", e.src.sent)
	}
}

func TestModeResetLifecycle(t *testing.T) {
	e := newEnv(t, "")
	c := e.signedIn()
	if code, _ := e.post(c, "/api/mode", `{"stealing":false}`); code != http.StatusNoContent || !e.src.stealingSet || e.src.stealing {
		t.Fatalf("stealing off: %d %+v", code, e.src)
	}
	if code, _ := e.post(c, "/api/mode", `{}`); code != http.StatusBadRequest {
		t.Fatalf("empty mode request: %d, want 400", code)
	}
	if code, _ := e.post(c, "/api/mode", `{"adaptive":true}`); code != http.StatusNoContent || !e.src.adaptive {
		t.Fatalf("mode: %d", code)
	}
	if code, _ := e.post(c, "/api/reset", `{}`); code != http.StatusNoContent || e.src.resets != 1 {
		t.Fatalf("reset: %d", code)
	}
	e.post(c, "/api/cluster", `{"action":"start"}`)
	e.post(c, "/api/cluster", `{"action":"standby"}`)
	if code, _ := e.post(c, "/api/cluster", `{"action":"explode"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown lifecycle action: %d", code)
	}
	if strings.Join(e.src.lifecycle, ",") != "start,standby" {
		t.Fatalf("lifecycle calls: %v", e.src.lifecycle)
	}
	// Without a showcase runner, scenarios are simply not there.
	if code, _ := e.post(c, "/api/scenario", `{"name":"tour"}`); code != http.StatusNotFound {
		t.Fatalf("scenario without a runner: %d", code)
	}
}

func TestDownloadsOnlyServeKnownFiles(t *testing.T) {
	e := newEnv(t, "")
	os.WriteFile(filepath.Join(e.src.dir, "events.csv"), []byte("t_ms,type\n"), 0o644)
	os.WriteFile(filepath.Join(e.src.dir, "secret.txt"), []byte("nope"), 0o644)
	c := e.signedIn()
	if code, body := e.get(c, "/api/download/events.csv"); code != 200 || !strings.HasPrefix(body, "t_ms") {
		t.Fatalf("events.csv: %d %q", code, body)
	}
	for _, p := range []string{"/api/download/secret.txt", "/api/download/..%2fsecret.txt", "/api/download/throughput.csv"} {
		if code, _ := e.get(c, p); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
}

func TestDigitsAndClassify(t *testing.T) {
	e := newEnv(t, "")
	c := e.signedIn()
	if code, body := e.get(c, "/api/digits"); code != http.StatusOK || !strings.Contains(body, `"jobId":7`) {
		t.Fatalf("digits: %d %s", code, body)
	}
	px := make([]string, 64)
	for i := range px {
		px[i] = "0"
	}
	px[27], px[35] = "16", "16"
	good := `{"pixels":[` + strings.Join(px, ",") + `]}`
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"too few pixels", `{"pixels":[1,2,3]}`, http.StatusBadRequest},
		{"pixel out of range", strings.Replace(good, "16", "17", 1), http.StatusBadRequest},
		{"ok", good, http.StatusOK},
	} {
		code, body := e.post(c, "/api/classify", tc.body)
		if code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, code, body, tc.want)
		}
		if tc.want == http.StatusOK {
			var res struct {
				Answers []map[string]any `json:"answers"`
				Scores  []float64        `json:"scores"`
			}
			if err := json.Unmarshal([]byte(body), &res); err != nil || len(res.Answers) != 1 || len(res.Scores) != 10 {
				t.Errorf("classify response: %s", body)
			}
		}
	}
	if len(e.src.images) != 1 || e.src.images[0][27] != 16 {
		t.Fatalf("images reaching the source: %v", e.src.images)
	}
}
