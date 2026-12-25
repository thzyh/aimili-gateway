package store

import (
	"context"
	"crypto/sha256"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMigrationsAreIdempotentAcrossReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "gateway.db")

	first, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("first open failed: %v", err)
	}
	v1, err := first.SchemaVersion(ctx)
	if err != nil || v1 < 21 {
		t.Fatalf("unexpected schema version after first open: %d, err=%v", v1, err)
	}
	_ = first.Close()

	second, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer second.Close()
	v2, err := second.SchemaVersion(ctx)
	if err != nil || v2 != v1 {
		t.Fatalf("schema version changed across reopen: %d -> %d, err=%v", v1, v2, err)
	}
}

func TestAdminAndSessionLifecycle(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.CreateAdmin(ctx, Admin{
		Username:          "admin",
		PasswordHash:      []byte("argon2id-demo-hash"),
		CreatedAt:         now,
		SecurityUpdatedAt: now,
	}); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	adm, err := st.GetAdmin(ctx)
	if err != nil || adm.Username != "admin" {
		t.Fatalf("get admin failed: %+v, err=%v", adm, err)
	}

	tokHash := sha256.Sum256([]byte("session-token"))
	csrfHash := sha256.Sum256([]byte("csrf-token"))
	if err := st.CreateSession(ctx, Session{
		TokenHash:     tokHash,
		CSRFTokenHash: csrfHash,
		CreatedAt:     now,
		LastActiveAt:  now,
		ExpiresAt:     now.Add(24 * time.Hour),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sess, err := st.GetSession(ctx, tokHash, now.Add(time.Minute))
	if err != nil || sess.ID == 0 {
		t.Fatalf("get session failed: %+v, err=%v", sess, err)
	}
	if err := st.RevokeSession(ctx, tokHash); err != nil {
		t.Fatalf("revoke session: %v", err)
	}
	if _, err := st.GetSession(ctx, tokHash, now.Add(2*time.Minute)); err == nil {
		t.Fatalf("expected revoked session to fail lookup")
	}
}

func TestV2IPIntelKeysCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	k := V2IPIntelKey{
		ID:              "ipk_test_1",
		Provider:        "ipapi_is",
		Label:           "Key 1",
		APIKey:          "demo-secret-key",
		QuotaLimit:      1000,
		QuotaPeriod:     "daily",
		PeriodKey:       now.Format("2006-01-02"),
		UsedCount:       3,
		RemoteRemaining: 997,
		LastStatus:      "valid",
		CreatedAt:       now,
	}
	if err := st.UpsertV2IPIntelKey(ctx, k); err != nil {
		t.Fatalf("upsert key: %v", err)
	}
	list, err := st.ListV2IPIntelKeys(ctx)
	if err != nil || len(list) != 1 || list[0].RemoteRemaining != 997 {
		t.Fatalf("unexpected keys list: %+v, err=%v", list, err)
	}
	if err := st.DeleteV2IPIntelKey(ctx, k.ID); err != nil {
		t.Fatalf("delete key: %v", err)
	}
	list2, err := st.ListV2IPIntelKeys(ctx)
	if err != nil || len(list2) != 0 {
		t.Fatalf("expected empty list after delete, got %+v, err=%v", list2, err)
	}
}
