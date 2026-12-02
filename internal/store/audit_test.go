package store

import "testing"

func TestAuditSearch(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, entry := range [][4]string{
		{"TEAM_1", "create", "one", "{}"},
		{"bob", "team_1.delete", "two", "{}"},
		{"carol", "update", "team_1", "{}"},
		{"teamX1", "update", "four", "{}"},
		{"dave", "update", "five", `{"name":"team_1"}`},
	} {
		if err := db.Audit(ctx, entry[0], entry[1], entry[2], entry[3]); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for offset := range 5 {
		entries, total, err := db.AuditPage(ctx, 1, offset, " Team_1 ")
		want := 1
		if offset == 4 {
			want = 0
		}
		if err != nil || total != 4 || len(entries) != want {
			t.Fatalf("offset %d: entries = %v, total = %d, err = %v", offset, entries, total, err)
		}
		for _, entry := range entries {
			seen[entry.Actor] = true
		}
	}
	if len(seen) != 4 || !seen["TEAM_1"] || !seen["bob"] || !seen["carol"] || !seen["dave"] {
		t.Fatalf("matching actors = %v", seen)
	}
}
