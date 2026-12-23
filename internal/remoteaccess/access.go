// Package remoteaccess enrolls this computer with a remote access service, keeps
// the credential and the approvals its owner gave here, and carries the requests
// those approvals allow.
package remoteaccess

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/alexgorbatchev/engine-cli/internal/sidecar"
)

const maxLabel = 80

// Library is one approval. The service receives it without the library's path.
type Library struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	AllowEdits bool   `json:"allow_edits"`
}

type Account struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Provider      string `json:"provider"`
}

type Enrollment struct {
	Code       string    `json:"code"`
	ExpiresAt  time.Time `json:"expires_at"`
	BrowserURL string    `json:"browser_url"`
}

type State string

const (
	Off     State = "off"
	On      State = "on"
	Removed State = "removed"
	Pending State = "pending"
	Claimed State = "claimed"
)

// Status is what the desktop may show. It never contains the credential.
type Status struct {
	State     State     `json:"state"`
	Reachable bool      `json:"reachable"`
	Name      string    `json:"name,omitempty"`
	Account   *Account  `json:"account,omitempty"`
	Libraries []Library `json:"libraries,omitempty"`
}

type saved struct {
	Origin    string    `json:"origin"`
	Seed      []byte    `json:"seed"`
	DeviceID  string    `json:"device_id,omitempty"`
	Name      string    `json:"name,omitempty"`
	Account   *Account  `json:"account,omitempty"`
	Libraries []Library `json:"libraries,omitempty"`
}

func (s saved) key() ed25519.PrivateKey { return ed25519.NewKeyFromSeed(s.Seed) }

func (s *saved) approved(key string) (Library, bool) {
	for _, library := range s.Libraries {
		if library.Key == key {
			return library, true
		}
	}
	return Library{Key: key}, false
}

// Access is one computer's relationship with one service.
type Access struct {
	client *client
	path   string
	timing timing

	mu         sync.Mutex // held for one whole operation, including its requests
	enrollment string
	claimed    *Account
	ended      bool // the service ended the enrollment and no Status has said so

	// What Serve may share now. It has its own lock so that sharing can stop
	// while an operation still waits for the service.
	shareMu sync.Mutex
	current *saved
	changed chan struct{}
}

// Open prepares access for one hosted origin. It neither creates a credential nor contacts the service.
func Open(origin, stateDir string) (*Access, error) {
	client, err := newClient(origin)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(origin))
	a := &Access{
		client: client, path: filepath.Join(stateDir, "remote-access", hex.EncodeToString(digest[:16])+".json"),
		timing: contractTiming, changed: make(chan struct{}),
	}
	state, _ := a.load() // Status reports an unreadable file. Nothing is shared until then.
	a.share(state)
	return a, nil
}

// share replaces what Serve may share. Unfinished enrollments share nothing.
func (a *Access) share(state *saved) {
	if state != nil && state.DeviceID == "" {
		state = nil
	}
	a.shareMu.Lock()
	defer a.shareMu.Unlock()
	if old := a.current; old == state || (old != nil && state != nil &&
		slices.Equal(old.Seed, state.Seed) && slices.Equal(old.Libraries, state.Libraries)) {
		return
	}
	if state != nil {
		state = &saved{Seed: slices.Clone(state.Seed), DeviceID: state.DeviceID, Libraries: slices.Clone(state.Libraries)}
	}
	a.current = state
	close(a.changed)
	a.changed = make(chan struct{})
}

// sharing returns what may be shared now, or nil, and a channel that closes when that changes.
func (a *Access) sharing() (*saved, <-chan struct{}) {
	a.shareMu.Lock()
	defer a.shareMu.Unlock()
	return a.current, a.changed
}

func (a *Access) approved(key string) (Library, bool) {
	state, _ := a.sharing()
	if state == nil {
		return Library{Key: key}, false
	}
	return state.approved(key)
}

// reread follows approvals that another process on this computer saved.
func (a *Access) reread() {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, _ := a.load()
	a.share(state)
}

// endedByService deletes the credential that the service refused. An operation
// may have replaced it already, and that one stays.
func (a *Access) endedByService(refused *saved) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, err := a.load()
	if err != nil || state == nil || !slices.Equal(state.Seed, refused.Seed) {
		a.share(state)
		return
	}
	a.ended = true
	_ = a.forget() // Sharing has stopped. Status finds a file that could not be deleted and asks again.
}

func (a *Access) load() (*saved, error) {
	data, err := os.ReadFile(a.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var state saved
	if err != nil || json.Unmarshal(data, &state) != nil || state.Origin != a.client.origin || len(state.Seed) != ed25519.SeedSize {
		return nil, ErrUnreadableState
	}
	return &state, nil
}

func (a *Access) save(ctx context.Context, state *saved) error {
	if err := sidecar.WriteJSON(ctx, a.path, state); err != nil {
		return err
	}
	a.share(state)
	return nil
}

func (a *Access) forget() error {
	a.share(nil)
	a.enrollment, a.claimed = "", nil
	if err := os.Remove(a.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Status asks the service whether this computer is still enrolled. A removed
// computer deletes its credential. An unreachable service leaves it alone.
func (a *Access) Status(ctx context.Context) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, err := a.load()
	if err != nil {
		return Status{}, err
	}
	if state == nil && a.ended {
		a.ended = false
		return Status{State: Removed, Reachable: true}, nil
	}
	if state == nil || (a.enrollment != "" && state.DeviceID == "") {
		return Status{State: Off}, nil
	}
	return a.refresh(ctx, state)
}

func (a *Access) refresh(ctx context.Context, state *saved) (Status, error) {
	var self struct {
		DeviceID  string `json:"device_id"`
		Name      string
		Account   *Account
		Libraries []Library
	}
	err := a.client.post(ctx, state.key(), "self", struct{}{}, &self)
	if errors.Is(err, ErrRemoved) || errors.Is(err, ErrNotEnrolled) {
		ended := Removed
		if state.DeviceID == "" {
			ended = Off
		}
		return Status{State: ended, Reachable: true}, a.forget()
	}
	if err != nil {
		if state.DeviceID == "" {
			return Status{}, err
		}
		return state.status(false), nil
	}
	state.DeviceID, state.Name, state.Account = self.DeviceID, self.Name, self.Account
	if err := a.save(ctx, state); err != nil {
		return Status{}, err
	}
	// The approval given on this computer decides, so a stale copy on the service is replaced.
	if !slices.Equal(self.Libraries, state.Libraries) {
		return a.publish(ctx, state)
	}
	return state.status(true), nil
}

func (s *saved) status(reachable bool) Status {
	return Status{State: On, Reachable: reachable, Name: s.Name, Account: s.Account, Libraries: s.Libraries}
}

func (a *Access) publish(ctx context.Context, state *saved) (Status, error) {
	libraries := state.Libraries
	if libraries == nil {
		libraries = []Library{}
	}
	var reply struct{}
	err := a.client.post(ctx, state.key(), "libraries", map[string]any{"libraries": libraries}, &reply)
	switch {
	case errors.Is(err, ErrRemoved), errors.Is(err, ErrNotEnrolled):
		return Status{State: Removed, Reachable: true}, a.forget()
	case errors.Is(err, ErrUnreachable):
		return state.status(false), nil
	case err != nil:
		return Status{}, err
	}
	return state.status(true), nil
}

// Enroll asks for a code that a signed-in browser can claim. Nothing is shared yet.
func (a *Access) Enroll(ctx context.Context, name string) (Enrollment, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ended = false
	for replaced := false; ; replaced = true {
		state, err := a.load()
		if err != nil {
			return Enrollment{}, err
		}
		if state == nil {
			state = &saved{Origin: a.client.origin, Seed: make([]byte, ed25519.SeedSize)}
			if _, err := rand.Read(state.Seed); err != nil {
				return Enrollment{}, err
			}
			if err := a.save(ctx, state); err != nil {
				return Enrollment{}, err
			}
		}
		var begun struct {
			EnrollmentID string    `json:"enrollment_id"`
			Code         string    `json:"code"`
			ExpiresAt    time.Time `json:"expires_at"`
		}
		err = a.client.post(ctx, state.key(), "enrollments", map[string]string{"name": Label(name, "Laptop"), "platform": platform()}, &begun)
		if errors.Is(err, ErrRemoved) && !replaced {
			// A removed key can never enroll again. Its replacement is a new laptop to the service.
			if err := a.forget(); err != nil {
				return Enrollment{}, err
			}
			continue
		}
		if err != nil {
			return Enrollment{}, err
		}
		a.enrollment, a.claimed = begun.EnrollmentID, nil
		return Enrollment{
			Code: begun.Code, ExpiresAt: begun.ExpiresAt,
			BrowserURL: a.client.origin + "/remote/enroll#" + url.Values{"code": {begun.Code}}.Encode(),
		}, nil
	}
}

// Poll reports whether a browser claimed the code, and for which account.
func (a *Access) Poll(ctx context.Context) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, err := a.load()
	if err != nil {
		return Status{}, err
	}
	if state == nil || a.enrollment == "" {
		return Status{}, ErrNoEnrollment
	}
	var reply struct {
		State   string
		Account *Account
	}
	if err := a.client.post(ctx, state.key(), "enrollments/status", map[string]string{"enrollment_id": a.enrollment}, &reply); err != nil {
		return Status{}, err
	}
	switch {
	case reply.State == "approved":
		a.enrollment, a.claimed = "", nil
		return a.refresh(ctx, state)
	case reply.State == "claimed" && reply.Account != nil:
		a.claimed = reply.Account
		return Status{State: Claimed, Reachable: true, Account: reply.Account}, nil
	}
	return Status{State: Pending, Reachable: true}, nil
}

// Approve shares libraries with the account that Poll reported. The approval is
// saved here first, so a lost reply can never leave a library shared unknowingly.
func (a *Access) Approve(ctx context.Context, accountID string, libraries []Library) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(libraries) == 0 {
		return Status{}, ErrNoLibraries
	}
	state, err := a.load()
	if err != nil {
		return Status{}, err
	}
	if state == nil || a.enrollment == "" {
		return Status{}, ErrNoEnrollment
	}
	if a.claimed == nil || a.claimed.ID != accountID {
		return Status{}, ErrAccountChanged
	}
	state.Account, state.Libraries = a.claimed, labelled(libraries)
	if err := a.save(ctx, state); err != nil {
		return Status{}, err
	}
	var reply struct {
		DeviceID string `json:"device_id"`
	}
	err = a.client.post(ctx, state.key(), "enrollments/approve", map[string]any{
		"enrollment_id": a.enrollment, "account_id": accountID, "libraries": state.Libraries,
	}, &reply)
	if err != nil {
		if errors.Is(err, ErrUnreachable) {
			return Status{}, err
		}
		state.Account, state.Libraries = nil, nil
		return Status{}, errors.Join(err, a.save(ctx, state))
	}
	a.enrollment, a.claimed = "", nil
	state.DeviceID = reply.DeviceID
	if err := a.save(ctx, state); err != nil {
		return Status{}, err
	}
	return a.refresh(ctx, state)
}

// SetLibraries replaces the approval. It takes effect here even when the service cannot be told yet.
func (a *Access) SetLibraries(ctx context.Context, libraries []Library) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, err := a.load()
	if err != nil {
		return Status{}, err
	}
	if state == nil || state.DeviceID == "" {
		return Status{}, ErrNotEnrolled
	}
	state.Libraries = labelled(libraries)
	if err := a.save(ctx, state); err != nil {
		return Status{}, err
	}
	return a.publish(ctx, state)
}

// Cancel ends a pending enrollment. An approval whose reply was lost may have
// succeeded, so cancelling that one removes the computer instead.
func (a *Access) Cancel(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, err := a.load()
	if err != nil {
		return err
	}
	if state == nil || a.enrollment == "" || state.DeviceID != "" {
		return nil
	}
	if len(state.Libraries) > 0 {
		told, err := a.remove(ctx)
		if err == nil && !told {
			return ErrUnreachable
		}
		return err
	}
	var reply struct{}
	// The code expires by itself, so an unreachable service needs no further attempt.
	_ = a.client.post(ctx, state.key(), "enrollments/cancel", map[string]string{"enrollment_id": a.enrollment}, &reply)
	return a.forget()
}

// Remove deletes the credential here whatever the service answers. It reports
// whether the service knows, because otherwise the account still lists this computer.
func (a *Access) Remove(ctx context.Context) (told bool, err error) {
	a.share(nil) // Sharing stops now, not when the service has answered.
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.remove(ctx)
}

func (a *Access) remove(ctx context.Context) (told bool, err error) {
	state, err := a.load()
	if err == nil && state != nil {
		var reply struct{}
		err = a.client.post(ctx, state.key(), "revoke", struct{}{}, &reply)
		told = err == nil || errors.Is(err, ErrRemoved) || errors.Is(err, ErrNotEnrolled)
	}
	return told || (err == nil && state == nil), a.forget()
}

func labelled(libraries []Library) []Library {
	result := make([]Library, 0, len(libraries))
	for _, library := range libraries {
		library.Name = Label(library.Name, "Engine Library")
		result = append(result, library)
	}
	return result
}

// Label makes one line of visible text that the service accepts as a name.
func Label(text, fallback string) string {
	text = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, text))
	for len(utf16.Encode([]rune(text))) > maxLabel {
		runes := []rune(text)
		text = strings.TrimSpace(string(runes[:len(runes)-1]))
	}
	if text == "" {
		return fallback
	}
	return text
}

func platform() string {
	switch runtime.GOOS {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	}
	return runtime.GOOS
}
