package browsergrant

import (
	"crypto/sha256"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const hostedOrigin = "https://engine.example"

func pairingForTest(t *testing.T) *Pairing {
	t.Helper()
	pairing, err := NewPairing(hostedOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pairing.Close)
	return pairing
}

func approveLibrary(t *testing.T, pairing *Pairing, access Access) string {
	t.Helper()
	code, err := pairing.Approve(access)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestPairingBindsAccessToOriginAndConsumesCode(t *testing.T) {
	for _, origin := range []string{"", "http://engine.example", hostedOrigin + "/", hostedOrigin + "?", "https://user@engine.example"} {
		if _, err := NewPairing(origin); err == nil {
			t.Errorf("accepted %q", origin)
		}
	}
	pairing := pairingForTest(t)
	if _, err := pairing.Approve(Access{}); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("approval unexpectedly accepted an empty library key", err)
	}
	access := Access{LibraryKey: "studio", AllowEdits: true}
	code := approveLibrary(t, pairing, access)
	if _, _, err := pairing.Exchange("https://other.example", code, "Safari"); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("foreign origin redeemed code", err)
	}
	if !regexp.MustCompile(`^[A-Z]{4} [0-9]{4}$`).MatchString(code) {
		t.Fatalf("unexpected code format %q", code)
	}
	typed := strings.ToLower(strings.ReplaceAll(code, " ", ""))
	session, secret, err := pairing.Exchange(hostedOrigin, typed, "Safari")
	if err != nil || secret == code || secret == session.ID || session.Access != access || session.ID == "" {
		t.Fatal("session did not preserve a distinct identity and scope", err)
	}
	if _, _, err := pairing.Exchange(hostedOrigin, code, "Safari"); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("consumed code redeemed twice", err)
	}
	for _, denied := range []string{"", "invalid", code, session.ID} {
		if _, err := pairing.Authorize(hostedOrigin, denied); !errors.Is(err, ErrPairingDenied) {
			t.Fatal("accepted a missing or invalid bearer credential", err)
		}
	}
	if _, err := pairing.Authorize("", secret); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("accepted a credential without the approved origin", err)
	}
	got, err := pairing.Authorize(hostedOrigin, secret)
	if err != nil || got.ID != session.ID || got.Access != access {
		t.Fatal("approved credential did not retain its scope", err)
	}
	deadline, ok := got.Context.Deadline()
	if !ok || !deadline.Equal(session.ExpiresAt) {
		t.Fatal("session context does not expire with the grant")
	}
	other, otherSecret, err := pairing.Exchange(hostedOrigin, approveLibrary(t, pairing, Access{LibraryKey: "annex"}), "Safari")
	if err != nil {
		t.Fatal(err)
	}
	active := pairing.Sessions()
	if len(active) != 2 || active[0].ID == active[1].ID || active[1].ExpiresAt.Before(active[0].ExpiresAt) {
		t.Fatal("local controller could not list distinct active sessions in expiration order")
	}
	if !pairing.Revoke(session.ID) || pairing.Revoke(session.ID) || got.Context.Err() == nil {
		t.Fatal("revocation did not invalidate the active session exactly once")
	}
	if _, err := pairing.Authorize(hostedOrigin, secret); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("revoked credential retained access", err)
	}
	if remaining, err := pairing.Authorize(hostedOrigin, otherSecret); err != nil || remaining.ID != other.ID || remaining.Context.Err() != nil {
		t.Fatal("revocation affected a different grant", err)
	}
}

func TestPairingExchangeIsSingleUseUnderConcurrency(t *testing.T) {
	pairing := pairingForTest(t)
	code := approveLibrary(t, pairing, Access{LibraryKey: "studio"})
	var successes atomic.Int32
	var requests sync.WaitGroup
	for range 12 {
		requests.Go(func() {
			if _, _, err := pairing.Exchange(hostedOrigin, code, "Safari"); err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrPairingDenied) {
				t.Error(err)
			}
		})
	}
	requests.Wait()
	if successes.Load() != 1 {
		t.Fatalf("%d callers redeemed a one-time code", successes.Load())
	}
}

func TestPairingExpiresCodesAndGrantsAndClosesOnShutdown(t *testing.T) {
	pairing := pairingForTest(t)
	access := Access{LibraryKey: "studio"}
	expiredCode := approveLibrary(t, pairing, access)
	codeKey := pairingCodeKey(expiredCode)
	expired := pairing.pending[codeKey]
	expired.expiresAt = time.Now().Add(-time.Minute)
	pairing.pending[codeKey] = expired
	if _, _, err := pairing.Exchange(hostedOrigin, expiredCode, "Safari"); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("expired code could be redeemed", err)
	}

	session, secret, err := pairing.Exchange(hostedOrigin, approveLibrary(t, pairing, access), "Safari")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pairingForTest(t).Authorize(hostedOrigin, secret); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("a fresh process accepted an earlier credential", err)
	}
	key := sha256.Sum256([]byte(secret))
	g := pairing.grants[key]
	g.session.ExpiresAt = time.Now().Add(-time.Minute)
	pairing.grants[key] = g
	if _, err := pairing.Authorize(hostedOrigin, secret); !errors.Is(err, ErrPairingDenied) || session.Context.Err() == nil {
		t.Fatal("expired grant retained access or active work", err)
	}

	active, secret, err := pairing.Exchange(hostedOrigin, approveLibrary(t, pairing, access), "Safari")
	if err != nil {
		t.Fatal(err)
	}
	for range maxPairings - 1 {
		approveLibrary(t, pairing, access)
	}
	if _, err := pairing.Approve(access); !errors.Is(err, ErrPairingUnavailable) {
		t.Fatal("approval accepted after capacity was reached", err)
	}
	if !pairing.Revoke(active.ID) {
		t.Fatal("could not free capacity by revoking a grant")
	}
	active, secret, err = pairing.Exchange(hostedOrigin, approveLibrary(t, pairing, access), "Safari")
	if err != nil {
		t.Fatal(err)
	}
	unused := pairing.pending
	pairing.Close()
	if len(unused) != 0 || active.Context.Err() == nil {
		t.Fatal("shutdown retained pairing codes or active work")
	}
	if _, err := pairing.Authorize(hostedOrigin, secret); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("shutdown retained access", err)
	}
	if _, err := pairing.Approve(access); !errors.Is(err, ErrPairingUnavailable) {
		t.Fatal("approval succeeded after shutdown", err)
	}
}

func TestPairingCodeRunsOutOfAttempts(t *testing.T) {
	pairing := pairingForTest(t)
	code := approveLibrary(t, pairing, Access{LibraryKey: "studio"})
	for range maxCodeAttempts {
		if _, _, err := pairing.Exchange(hostedOrigin, "wrong", "Safari"); !errors.Is(err, ErrPairingDenied) {
			t.Fatal("incorrect code accepted", err)
		}
	}
	if _, _, err := pairing.Exchange(hostedOrigin, code, "Safari"); !errors.Is(err, ErrPairingDenied) {
		t.Fatal("code survived too many incorrect attempts", err)
	}
	newCode := approveLibrary(t, pairing, Access{LibraryKey: "studio"})
	if _, _, err := pairing.Exchange(hostedOrigin, newCode, "Safari"); err != nil {
		t.Fatal("new approval did not recover after failed attempts", err)
	}
}
