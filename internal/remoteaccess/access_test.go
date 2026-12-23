package remoteaccess

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// The hosted service tests this same vector. Change both together.
func TestSignatureMatchesTheServicesVector(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	key := ed25519.NewKeyFromSeed(seed)
	message := signedMessage("https://music.example.com", "POST", "/api/device/v1/enrollments", "challenge-1", []byte(`{"name":"Studio laptop","platform":"macOS"}`))
	if got := base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey)); got != "A6EHv_POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg" {
		t.Fatal("public key", got)
	}
	if got := base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, message)); got != "Kg2YnvVT0oUJYcyMrvgPE2hVUi6hj_rpHeKuOdXYxqSLRjMGkfe5mwTQo5zrnJ784fe5mEbYplqseh1UVgzmAw" {
		t.Fatal("signature", got)
	}
}

func TestOnlyAnExactSafeOriginIsAccepted(t *testing.T) {
	for _, origin := range []string{"https://music.example.com", "https://music.example.com:8443", "http://localhost:4710", "http://127.0.0.1:4710"} {
		if _, err := Open(origin, t.TempDir()); err != nil {
			t.Error(origin, err)
		}
	}
	for _, origin := range []string{"", "music.example.com", "http://music.example.com", "https://music.example.com/", "https://me@music.example.com", "https://music.example.com#a", "ftp://localhost", "https://%zz"} {
		if _, err := Open(origin, t.TempDir()); !errors.Is(err, ErrInvalidOrigin) {
			t.Error(origin, err)
		}
	}
}

func TestLabelIsOneVisibleLineTheServiceAccepts(t *testing.T) {
	for input, want := range map[string]string{
		"  Studio\n laptop ":       "Studio laptop",
		"a\u202eb\u2028c":          "abc",
		"\u200b":                   "Laptop",
		strings.Repeat("🎧", 60):    strings.Repeat("🎧", 40),
		strings.Repeat("a", 100):   strings.Repeat("a", 80),
		"Björk’s MacBook (studio)": "Björk’s MacBook (studio)",
	} {
		if got := Label(input, "Laptop"); got != want {
			t.Errorf("Label(%q) = %q", input, got)
		}
	}
}

// service answers as the hosted contract describes for one enrollment.
type service struct {
	t        *testing.T
	server   *httptest.Server
	account  *Account
	keys     map[string]string // public key to "enrolled" or "removed"
	shared   []Library
	calls    []string
	lose     string // answer this action, then drop the reply
	refuse   string // answer this action with refuseAs
	refuseAs string
	status   int
	mu       sync.Mutex
	laptops  chan *websocket.Conn
}

func startService(t *testing.T) *service {
	s := &service{t: t, keys: map[string]string{}, status: http.StatusOK, laptops: make(chan *websocket.Conn, 8)}
	s.server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.server.Close)
	return s
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	action := strings.TrimPrefix(r.URL.Path, devicePath)
	if action == "challenge" {
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": "once"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, action)
	sent := r.Header.Get("Engine-Device-Key")
	public, _ := base64.RawURLEncoding.DecodeString(sent)
	signature, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Engine-Device-Signature"))
	if r.Header.Get("Origin") != "" || !ed25519.Verify(public, signedMessage(s.server.URL, r.Method, r.URL.Path, "once", body), signature) {
		s.t.Error("invalid device request", action)
	}
	refuse := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": "server text"}})
	}
	if s.refuse == action {
		refuse(s.status, s.refuseAs)
		return
	}
	if s.keys[sent] == "removed" {
		refuse(http.StatusForbidden, "device_revoked")
		return
	}
	var reply any
	switch action {
	case "enrollments":
		reply = map[string]string{"enrollment_id": "pending-1", "code": "ABCD 1234", "expires_at": "2026-12-23T12:00:00Z"}
	case "enrollments/status":
		switch {
		case s.keys[sent] == "enrolled":
			reply = map[string]string{"state": "approved", "device_id": "device-1"}
		case s.account != nil:
			reply = map[string]any{"state": "claimed", "account": s.account}
		default:
			reply = map[string]string{"state": "pending"}
		}
	case "enrollments/approve":
		var approval struct{ Libraries []Library }
		_ = json.Unmarshal(body, &approval)
		s.keys[sent], s.shared = "enrolled", approval.Libraries
		reply = map[string]string{"device_id": "device-1"}
	case "enrollments/cancel":
		reply = map[string]bool{"cancelled": true}
	default:
		if s.keys[sent] != "enrolled" {
			refuse(http.StatusNotFound, "device_not_enrolled")
			return
		}
		switch action {
		case "connect":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				s.t.Error(err)
				return
			}
			s.laptops <- conn
			return
		case "self":
			reply = map[string]any{"device_id": "device-1", "name": "Renamed laptop", "account": s.account, "libraries": s.shared}
		case "libraries":
			var approval struct{ Libraries []Library }
			_ = json.Unmarshal(body, &approval)
			s.shared = approval.Libraries
			reply = approval
		case "revoke":
			s.keys[sent] = "removed"
			reply = map[string]bool{"revoked": true}
		}
	}
	if s.lose == action {
		s.lose = ""
		panic(http.ErrAbortHandler)
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func (s *service) removeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.keys {
		s.keys[key] = "removed"
	}
}

func open(t *testing.T, s *service, dir string) *Access {
	t.Helper()
	access, err := Open(s.server.URL, dir)
	if err != nil {
		t.Fatal(err)
	}
	return access
}

func credential(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "remote-access", "*"))
	if len(files) == 0 {
		return ""
	}
	if len(files) > 1 {
		t.Fatal("more than one credential", files)
	}
	return files[0]
}

var (
	owner  = &Account{ID: "account-1", Name: "Dana", Email: "dana@example.com", Provider: "id.example.com"}
	shared = []Library{{Key: "abc", Name: "Engine Library", AllowEdits: true}}
)

func enrolled(t *testing.T, s *service, dir string) *Access {
	t.Helper()
	ctx := context.Background()
	access := open(t, s, dir)
	if _, err := access.Enroll(ctx, "Studio"); err != nil {
		t.Fatal(err)
	}
	s.account = owner
	if status, err := access.Poll(ctx); err != nil || status.State != Claimed {
		t.Fatal(status, err)
	}
	if status, err := access.Approve(ctx, owner.ID, shared); err != nil || status.State != On {
		t.Fatal(status, err)
	}
	return access
}

func TestEnrollmentNeedsTheAccountThatWasShown(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := startService(t)
	access := open(t, s, dir)
	if status, err := access.Status(ctx); err != nil || status.State != Off || len(s.calls) != 0 || credential(t, dir) != "" {
		t.Fatal("a computer that never enrolled contacted the service or made a key", status, err, s.calls)
	}
	if _, err := access.Poll(ctx); !errors.Is(err, ErrNoEnrollment) {
		t.Fatal(err)
	}
	if _, err := access.Approve(ctx, owner.ID, shared); !errors.Is(err, ErrNoEnrollment) {
		t.Fatal(err)
	}
	begun, err := access.Enroll(ctx, "Studio")
	if err != nil || begun.Code != "ABCD 1234" || begun.BrowserURL != s.server.URL+"/remote/enroll#code=ABCD+1234" {
		t.Fatal(begun, err)
	}
	if status, err := access.Status(ctx); err != nil || status.State != Off {
		t.Fatal("a pending enrollment is not remote access", status, err)
	}
	if status, err := access.Poll(ctx); err != nil || status.State != Pending {
		t.Fatal(status, err)
	}
	if _, err := access.Approve(ctx, owner.ID, shared); !errors.Is(err, ErrAccountChanged) {
		t.Fatal("approved before an account was shown", err)
	}
	s.account = owner
	if status, err := access.Poll(ctx); err != nil || status.State != Claimed || *status.Account != *owner {
		t.Fatal(status, err)
	}
	if _, err := access.Approve(ctx, "account-2", shared); !errors.Is(err, ErrAccountChanged) {
		t.Fatal("approved an account that was not shown", err)
	}
	if _, err := access.Approve(ctx, owner.ID, nil); !errors.Is(err, ErrNoLibraries) {
		t.Fatal(err)
	}
	status, err := access.Approve(ctx, owner.ID, shared)
	if err != nil || status.State != On || !status.Reachable || status.Name != "Renamed laptop" || status.Libraries[0] != shared[0] {
		t.Fatal(status, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(credential(t, dir)); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("credential is readable by others", info.Mode(), err)
		}
	}
	// A new process still acts as the same laptop, also without a connection.
	next := open(t, s, dir)
	if status, err := next.Status(ctx); err != nil || status.State != On || !status.Reachable {
		t.Fatal(status, err)
	}
	s.server.Close()
	if status, err := next.Status(ctx); err != nil || status.State != On || status.Reachable || status.Account.Email != owner.Email {
		t.Fatal("an outage must not end enrollment", status, err)
	}
}

func TestRemovalElsewhereDeletesTheCredentialAndANewOneReplacesIt(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := startService(t)
	access := enrolled(t, s, dir)
	if _, err := access.Enroll(ctx, "Studio"); err != nil {
		t.Fatal(err)
	}
	s.removeAll()
	// Enrolling with the removed key makes a new key, once.
	if _, err := access.Enroll(ctx, "Studio"); err != nil || len(s.calls) < 2 {
		t.Fatal(err)
	}
	if err := access.Cancel(ctx); err != nil || credential(t, dir) != "" {
		t.Fatal("a cancelled enrollment kept its key", err)
	}
	if err := access.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	for name, observe := range map[string]func(*Access) (Status, error){
		"status":    func(a *Access) (Status, error) { return a.Status(ctx) },
		"libraries": func(a *Access) (Status, error) { return a.SetLibraries(ctx, nil) },
	} {
		access = enrolled(t, s, dir)
		s.removeAll()
		status, err := observe(access)
		if err != nil || status.State != Removed || credential(t, dir) != "" {
			t.Fatal(name, status, err)
		}
	}
	s.refuse, s.refuseAs, s.status = "enrollments", "device_revoked", http.StatusForbidden
	if _, err := access.Enroll(ctx, "Studio"); !errors.Is(err, ErrRemoved) {
		t.Fatal("a service that refuses every key was asked forever", err)
	}
}

func TestLostApprovalReplyIsRecovered(t *testing.T) {
	ctx := context.Background()
	begin := func(t *testing.T) (*service, *Access, string) {
		dir := t.TempDir()
		s := startService(t)
		access := open(t, s, dir)
		if _, err := access.Enroll(ctx, "Studio"); err != nil {
			t.Fatal(err)
		}
		s.account = owner
		if _, err := access.Poll(ctx); err != nil {
			t.Fatal(err)
		}
		s.lose = "enrollments/approve"
		if _, err := access.Approve(ctx, owner.ID, shared); !errors.Is(err, ErrUnreachable) {
			t.Fatal(err)
		}
		return s, access, dir
	}
	t.Run("by asking again", func(t *testing.T) {
		_, access, _ := begin(t)
		if status, err := access.Poll(ctx); err != nil || status.State != On || status.Libraries[0] != shared[0] {
			t.Fatal(status, err)
		}
	})
	t.Run("by the next process", func(t *testing.T) {
		s, _, dir := begin(t)
		if status, err := open(t, s, dir).Status(ctx); err != nil || status.State != On || status.Libraries[0] != shared[0] {
			t.Fatal(status, err)
		}
	})
	t.Run("by cancelling, which removes the laptop", func(t *testing.T) {
		s, access, dir := begin(t)
		if err := access.Cancel(ctx); err != nil || credential(t, dir) != "" {
			t.Fatal(err)
		}
		for _, state := range s.keys {
			if state != "removed" {
				t.Fatal("cancelled laptop is still enrolled")
			}
		}
	})
	t.Run("by cancelling without a connection", func(t *testing.T) {
		s, access, dir := begin(t)
		s.server.Close()
		if err := access.Cancel(ctx); !errors.Is(err, ErrUnreachable) || credential(t, dir) != "" {
			t.Fatal(err)
		}
	})
	t.Run("not while the service is away", func(t *testing.T) {
		s, _, dir := begin(t)
		s.server.Close()
		if _, err := open(t, s, dir).Status(ctx); !errors.Is(err, ErrUnreachable) || credential(t, dir) == "" {
			t.Fatal(err)
		}
	})
}

func TestARefusedApprovalSharesNothing(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := startService(t)
	access := open(t, s, dir)
	if _, err := access.Enroll(ctx, ""); err != nil {
		t.Fatal(err)
	}
	s.account = owner
	if _, err := access.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	s.refuse, s.refuseAs, s.status = "enrollments/approve", string(ErrAccountChanged), http.StatusConflict
	if _, err := access.Approve(ctx, owner.ID, shared); !errors.Is(err, ErrAccountChanged) {
		t.Fatal(err)
	}
	if state, err := access.load(); err != nil || state.Libraries != nil || state.DeviceID != "" {
		t.Fatal(state, err)
	}
	// Once the enrollment is abandoned, its unused key goes too.
	if status, err := open(t, s, dir).Status(ctx); err != nil || status.State != Off || credential(t, dir) != "" {
		t.Fatal(status, err)
	}
}

func TestTheApprovalGivenHereWins(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := startService(t)
	access := enrolled(t, s, dir)
	s.shared = []Library{{Key: "abc", Name: "Engine Library", AllowEdits: true}, {Key: "def", Name: "Never approved"}}
	if status, err := access.Status(ctx); err != nil || len(status.Libraries) != 1 || len(s.shared) != 1 {
		t.Fatal("the service widened the approval", status, err)
	}
	readOnly := []Library{{Key: "abc", Name: "Engine Library"}}
	s.refuse, s.status, s.refuseAs = "libraries", http.StatusBadGateway, "upstream"
	if status, err := access.SetLibraries(ctx, readOnly); err != nil || status.Reachable || status.Libraries[0].AllowEdits {
		t.Fatal(status, err)
	}
	s.refuse = ""
	if status, err := open(t, s, dir).Status(ctx); err != nil || !status.Reachable || s.shared[0].AllowEdits {
		t.Fatal("the narrower approval was not sent later", status, err)
	}
	if _, err := access.SetLibraries(ctx, nil); err != nil || len(s.shared) != 0 {
		t.Fatal(err, s.shared)
	}
	s.refuse, s.status, s.refuseAs = "libraries", http.StatusBadRequest, "invalid_request"
	if _, err := access.SetLibraries(ctx, readOnly); err == nil || err.Error() != "invalid_request" {
		t.Fatal(err)
	}
	if _, err := open(t, s, t.TempDir()).SetLibraries(ctx, readOnly); !errors.Is(err, ErrNotEnrolled) {
		t.Fatal(err)
	}
}

func TestRemovingHereAlwaysDeletesTheCredential(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := startService(t)
	if told, err := enrolled(t, s, dir).Remove(ctx); err != nil || !told || credential(t, dir) != "" {
		t.Fatal(told, err)
	}
	if told, err := open(t, s, dir).Remove(ctx); err != nil || !told {
		t.Fatal("nothing to remove is not a failure", told, err)
	}
	access := enrolled(t, s, dir)
	s.server.Close()
	if told, err := access.Remove(ctx); err != nil || told || credential(t, dir) != "" {
		t.Fatal(told, err)
	}
}

func TestADamagedCredentialIsNeverReplacedSilently(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := startService(t)
	access := enrolled(t, s, dir)
	if err := os.WriteFile(credential(t, dir), []byte(`{"seed":"AA=="}`), 0600); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"status":    func() error { _, err := access.Status(ctx); return err },
		"enroll":    func() error { _, err := access.Enroll(ctx, "x"); return err },
		"poll":      func() error { _, err := access.Poll(ctx); return err },
		"approve":   func() error { _, err := access.Approve(ctx, owner.ID, shared); return err },
		"libraries": func() error { _, err := access.SetLibraries(ctx, shared); return err },
		"cancel":    func() error { return access.Cancel(ctx) },
	} {
		if err := call(); !errors.Is(err, ErrUnreadableState) {
			t.Error(name, err)
		}
	}
	if told, err := access.Remove(ctx); err != nil || told || credential(t, dir) != "" {
		t.Fatal(told, err)
	}
}

func TestServerTextNeverBecomesAnError(t *testing.T) {
	s := startService(t)
	s.refuse, s.status, s.refuseAs = "enrollments", http.StatusBadRequest, "Bearer secret <b>"
	if _, err := open(t, s, t.TempDir()).Enroll(context.Background(), "x"); !errors.Is(err, ErrUnreachable) {
		t.Fatal(err)
	}
}
