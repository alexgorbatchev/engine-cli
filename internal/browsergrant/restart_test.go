package browsergrant

import (
	"testing"
)

func TestManagedRestartPreservesOnlyLiveApprovedCredentials(t *testing.T) {
	const origin = "https://music.example.com"
	old, _ := NewPairing(origin)
	defer old.Close()
	approval := Access{LibraryKey: "library"}
	issue := func() (Session, string) {
		code, err := old.Approve(approval)
		if err != nil {
			t.Fatal(err)
		}
		s, token, err := old.Exchange(origin, code, "Safari")
		if err != nil {
			t.Fatal(err)
		}
		return s, token
	}
	keep, token := issue()
	revoke, denied := issue()
	old.Revoke(revoke.ID)
	saved := old.StopForUpdate()
	if _, err := old.Authorize(origin, token); err == nil {
		t.Fatal("old process still authorizes")
	}
	next, _ := NewPairing(origin)
	defer next.Close()
	if next.ResumeAfterUpdate(saved, func(string) bool { return false }) == nil {
		t.Fatal("resumed unselected library")
	}
	if err := next.ResumeAfterUpdate(saved, func(key string) bool { return key == approval.LibraryKey }); err != nil {
		t.Fatal(err)
	}
	got, err := next.Authorize(origin, token)
	if err != nil || got.ID != keep.ID || got.Browser != "Safari" || got.Access != keep.Access || !got.ExpiresAt.Equal(keep.ExpiresAt) {
		t.Fatal(got, err)
	}
	if _, err := next.Authorize(origin, denied); err == nil {
		t.Fatal("revoked token restored")
	}
}
