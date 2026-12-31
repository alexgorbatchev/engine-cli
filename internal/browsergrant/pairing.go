// Package browsergrant manages browser grants issued by the local application.
package browsergrant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	codeLifetime    = 5 * time.Minute
	sessionLifetime = 12 * time.Hour
	maxPairings     = 32
	maxCodeAttempts = 10
)

var (
	ErrPairingUnavailable = errors.New("pairing unavailable")
	ErrPairingDenied      = errors.New("pairing denied")
)

// Access names the library and optional permissions explicitly approved locally.
type Access struct {
	LibraryKey  string
	AllowEdits  bool
	AllowBrowse bool
	// AllowFetch lets the browser download tracks and add them to the
	// collection. It is approved apart from AllowEdits, so a controller that
	// only knows about edits never grants it.
	AllowFetch bool
}

// Session contains safe metadata for the local application. The credential is
// returned only by Exchange and never stored in this value.
type Session struct {
	ID        string
	Browser   string // Display name reported at pairing; empty when unrecognized.
	Access    Access
	ExpiresAt time.Time
	Context   context.Context
}

type approval struct {
	access    Access
	expiresAt time.Time
	attempts  int
}

type grant struct {
	session Session
	cancel  context.CancelFunc
}

// Pairing binds codes and grants to one HTTPS origin for its entire lifetime.
// Pairing codes and grants are held in memory so a restart invalidates them.
type Pairing struct {
	mu      sync.Mutex
	origin  string
	closed  bool
	pending map[[sha256.Size]byte]approval
	grants  map[[sha256.Size]byte]grant
}

func NewPairing(origin string) (*Pairing, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || origin != "https://"+u.Host {
		return nil, errors.New("companion origin must be an exact HTTPS origin")
	}
	return &Pairing{
		origin:  origin,
		pending: make(map[[sha256.Size]byte]approval),
		grants:  make(map[[sha256.Size]byte]grant),
	}, nil
}

// Approve is called by the local application after the owner chooses a
// registered library. The resulting code is usable once at the paired origin.
func (p *Pairing) Approve(access Access) (string, error) {
	if access.LibraryKey == "" || (access.AllowFetch && !access.AllowEdits) {
		return "", ErrPairingDenied
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.prune(now)
	if p.closed || len(p.pending)+len(p.grants) >= maxPairings {
		return "", ErrPairingUnavailable
	}
	for {
		code, err := newPairingCode()
		if err != nil {
			return "", err
		}
		key := pairingCodeKey(code)
		if _, exists := p.pending[key]; !exists {
			p.pending[key] = approval{access: access, expiresAt: now.Add(codeLifetime), attempts: maxCodeAttempts}
			return code, nil
		}
	}
}

func newPairingCode() (string, error) {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const digits = 10000
	value, err := rand.Int(rand.Reader, big.NewInt(26*26*26*26*digits))
	if err != nil {
		return "", err
	}
	n := value.Int64()
	var prefix [4]byte
	for i, index := len(prefix)-1, n/digits; i >= 0; i-- {
		prefix[i] = letters[index%26]
		index /= 26
	}
	return fmt.Sprintf("%s %04d", prefix, n%digits), nil
}

func pairingCodeKey(code string) [sha256.Size]byte {
	return sha256.Sum256([]byte(strings.ToUpper(strings.Join(strings.Fields(code), ""))))
}

func (p *Pairing) Exchange(origin, code, browser string) (Session, string, error) {
	if origin != p.origin || code == "" {
		return Session{}, "", ErrPairingDenied
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.prune(now)
	key := pairingCodeKey(code)
	approved, ok := p.pending[key]
	if !ok {
		// Every incorrect guess uses an attempt against each live code.
		for key, pending := range p.pending {
			pending.attempts--
			if pending.attempts == 0 {
				delete(p.pending, key)
			} else {
				p.pending[key] = pending
			}
		}
		return Session{}, "", ErrPairingDenied
	}
	delete(p.pending, key)
	expiresAt := now.Add(sessionLifetime)
	ctx, cancel := context.WithDeadline(context.Background(), expiresAt)
	session := Session{ID: rand.Text(), Browser: browser, Access: approved.access, ExpiresAt: expiresAt, Context: ctx}
	secret := rand.Text()
	p.grants[sha256.Sum256([]byte(secret))] = grant{session: session, cancel: cancel}
	return session, secret, nil
}

func (p *Pairing) Authorize(origin, secret string) (Session, error) {
	if origin != p.origin || secret == "" {
		return Session{}, ErrPairingDenied
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	g, ok := p.grants[sha256.Sum256([]byte(secret))]
	if !ok {
		return Session{}, ErrPairingDenied
	}
	return g.session, nil
}

// Sessions returns active grants to the local controller in expiration order.
func (p *Pairing) Sessions() []Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	sessions := make([]Session, 0, len(p.grants))
	for _, g := range p.grants {
		sessions = append(sessions, g.session)
	}
	slices.SortFunc(sessions, func(a, b Session) int {
		if order := a.ExpiresAt.Compare(b.ExpiresAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return sessions
}

// Revoke invalidates the credential and signals in-flight consumers through
// the session context. Acknowledged mutations still follow Engine's job rules.
func (p *Pairing) Revoke(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, g := range p.grants {
		if g.session.ID == id {
			delete(p.grants, key)
			g.cancel()
			return true
		}
	}
	return false
}

func (p *Pairing) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, g := range p.grants {
		g.cancel()
	}
	clear(p.pending)
	clear(p.grants)
}

// prune is called with p.mu held.
func (p *Pairing) prune(now time.Time) {
	for key, a := range p.pending {
		if !now.Before(a.expiresAt) {
			delete(p.pending, key)
		}
	}
	for key, g := range p.grants {
		if !now.Before(g.session.ExpiresAt) {
			delete(p.grants, key)
			g.cancel()
		}
	}
}
