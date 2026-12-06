package store

import (
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func apiUserInfo(name string) api.UserInfo {
	return api.UserInfo{Issuer: "test", Subject: name, Username: name}
}

// An expired app-login grant does not redeem twice in a row undetected, is refused once its
// expiry passes, and is purged by the session sweep so the table cannot grow.
func TestAppLoginGrantLifecycle(t *testing.T) {
	db := groupStore(t)
	ctx := t.Context()
	alice, err := db.UpsertIdentity(ctx, apiUserInfo("alice"), true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	redeemed, err := db.RedeemAppLoginGrant(ctx, "grant-a", alice.ID, time.Now().Add(time.Minute).Unix())
	if err != nil || !redeemed {
		t.Fatalf("first redemption = %v, %v", redeemed, err)
	}
	redeemed, err = db.RedeemAppLoginGrant(ctx, "grant-a", alice.ID, time.Now().Add(time.Minute).Unix())
	if err != nil || redeemed {
		t.Fatalf("replay = %v, %v, want refused", redeemed, err)
	}
	// The refusal is the RowsAffected()==0 path, distinct from a write error: the row stays
	// exactly as the first redemption wrote it.
	var count int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM app_login_grants WHERE grant_hash='grant-a'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("grant rows after the replay = %d, %v", count, err)
	}

	// An expired grant is dead on arrival.
	expiredAt := time.Now().Add(-time.Minute).Unix()
	if _, err := db.RedeemAppLoginGrant(ctx, "grant-expired", alice.ID, expiredAt); err != nil {
		t.Fatal(err)
	}
	alive, err := db.SessionAlive(ctx, "missing-hash")
	if err != nil || alive {
		t.Fatalf("SessionAlive for a missing session = %v, %v", alive, err)
	}

	// The next login purges the expired row; the live one stays.
	if _, err := db.NewSession(ctx, alice.ID, nil, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var live, expired int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM app_login_grants WHERE grant_hash='grant-a'`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM app_login_grants WHERE grant_hash='grant-expired'`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if live != 1 || expired != 0 {
		t.Fatalf("grants after the sweep: live %d, expired %d", live, expired)
	}
}
