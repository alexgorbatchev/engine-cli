package browsergrant

import (
	"context"
	"crypto/sha256"
	"time"
)

// RestartGrant carries only the credential digest and its original scope and deadline.
// The controller transfers it once, privately, during a managed update.
type RestartGrant struct {
	Digest    [sha256.Size]byte
	ID        string
	Browser   string
	Access    Access
	ExpiresAt time.Time
}

type Restart struct {
	Origin string
	Grants []RestartGrant
}

func (p *Pairing) StopForUpdate() Restart {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	result := Restart{Origin: p.origin}
	p.closed = true
	for digest, grant := range p.grants {
		result.Grants = append(result.Grants, RestartGrant{digest, grant.session.ID, grant.session.Browser, grant.session.Access, grant.session.ExpiresAt})
		grant.cancel()
	}
	clear(p.pending)
	clear(p.grants)
	return result
}

func (p *Pairing) ResumeAfterUpdate(saved Restart, allowed func(string) bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.grants) != 0 || len(p.pending) != 0 || saved.Origin != p.origin || len(saved.Grants) > maxPairings {
		return ErrPairingDenied
	}
	now := time.Now()
	for _, grant := range saved.Grants {
		if grant.ID == "" || !allowed(grant.Access.LibraryKey) || grant.ExpiresAt.After(now.Add(sessionLifetime)) {
			return ErrPairingDenied
		}
	}
	for _, saved := range saved.Grants {
		if !now.Before(saved.ExpiresAt) {
			continue
		}
		ctx, cancel := context.WithDeadline(context.Background(), saved.ExpiresAt)
		p.grants[saved.Digest] = grant{Session{saved.ID, saved.Browser, saved.Access, saved.ExpiresAt, ctx}, cancel}
	}
	return nil
}
