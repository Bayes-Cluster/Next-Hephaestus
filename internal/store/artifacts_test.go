package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

func errorCode(err error) string {
	var detail api.Error
	errors.As(err, &detail)
	return detail.Code
}

func TestArtifactPublicationPolicy(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := db.CreateArtifact(ctx, owner.ID, "alice", "dataset", "training")
	if err != nil {
		t.Fatal(err)
	}
	for version, expected := range []string{"rejected", "copying", "copying"} {
		n := version + 1
		if n > 1 {
			if _, err := db.AddArtifactVersion(ctx, owner.ID, a.ID); err != nil {
				t.Fatal(err)
			}
		}
		if n == 3 {
			if err := db.SetPublicApproval(ctx, false, "admin"); err != nil {
				t.Fatal(err)
			}
		}
		v, err := db.RequestPublication(ctx, "another-admin", a.ID, n, true, true)
		if err != nil {
			t.Fatal(err)
		}
		if n < 3 {
			if v.Status != "pending_approval" {
				t.Fatalf("default status = %s", v.Status)
			}
			v, err = db.DecidePublication(ctx, v.ID, "admin", n == 2)
			if err != nil {
				t.Fatal(err)
			}
		}
		if v.Status != expected {
			t.Fatalf("v%d status = %s, want %s", n, v.Status, expected)
		}
	}
	copies, err := db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 {
		t.Fatalf("copy queue: %v, %v", copies, err)
	}
	copy := copies[0]
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, owner.ID, a.ID, copy.Version, true, false); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, true); err != nil {
		t.Fatal(err)
	}
	copies, err = db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 || copies[0].Attempt != copy.Attempt+1 {
		t.Fatalf("retry queue: %v, %v", copies, err)
	}
}

func TestSaveJobArtifactVersions(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Role: "admin"}
	if err := db.CreateGroup(ctx, "lab", "admin"); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"alice", "bob", "carol"} {
		if err := db.SetGroupMember(ctx, platform, "lab", member, "member"); err != nil {
			t.Fatal(err)
		}
	}
	save := JobArtifactSave{TenantID: "alice", Group: "lab", Owner: "alice", Type: "model", Name: "weights", Source: "workspace:runs/train/one"}
	keyed := func(key, job string) JobArtifactSave {
		s := save
		s.Key, s.JobUID = key, job
		return s
	}
	first, err := db.SaveJobArtifact(ctx, keyed("first", "job-1"))
	if err != nil || first.Version != 1 || first.Status != "private" || first.ArtifactID == "" ||
		!reflect.DeepEqual(first.Import, &api.ArtifactImportState{Status: "importing", JobUID: "job-1"}) {
		t.Fatalf("first save = %+v, %v", first, err)
	}
	second, err := db.SaveJobArtifact(ctx, keyed("second", "job-2"))
	if err != nil || second.ArtifactID != first.ArtifactID || second.Version != 2 || second.Import.JobUID != "job-2" {
		t.Fatalf("second save = %+v, %v", second, err)
	}

	// A retry returns the version the first request stored and adds none.
	for range 2 {
		if v, err := db.SaveJobArtifact(ctx, keyed("first", "job-1")); err != nil || v.ID != first.ID {
			t.Fatalf("retry = %+v, %v, want version %s", v, err, first.ID)
		}
	}
	if stored, found, err := db.SavedJobArtifact(ctx, keyed("first", "job-1")); err != nil || !found || stored.ID != first.ID {
		t.Fatalf("stored save = %+v, %v, found %t", stored, err, found)
	}
	renamed, retyped := keyed("first", "job-1"), keyed("first", "job-1")
	renamed.Name, retyped.Type = "other", "dataset"
	for _, other := range []JobArtifactSave{keyed("first", "job-9"), renamed, retyped} {
		if _, err := db.SaveJobArtifact(ctx, other); errorCode(err) != "CONFLICT" {
			t.Errorf("key reused for %+v: %v, want CONFLICT", other, err)
		}
	}
	foreign := keyed("first", "job-1")
	foreign.TenantID = "bob"
	if _, found, err := db.SavedJobArtifact(ctx, foreign); err != nil || found {
		t.Fatalf("another tenant found the save: %v, found %t", err, found)
	}

	imports, err := db.ArtifactImports(ctx)
	if err != nil || len(imports) != 2 || imports[0].ID != first.ID || imports[1].ID != second.ID ||
		imports[0].TenantID != "alice" || imports[0].Namespace != "u-alice" || imports[0].Group != "lab" || imports[0].Source != save.Source {
		t.Fatalf("imports = %+v, %v", imports, err)
	}
	const failure = "BackoffLimitExceeded: Job has reached the specified backoff limit"
	if err := db.FinishArtifactImport(ctx, first.ID, false, failure); err != nil {
		t.Fatal(err)
	}
	// An import ends once: a late success does not overwrite its recorded failure.
	if err := db.FinishArtifactImport(ctx, first.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactImport(ctx, second.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	items, err := db.Artifacts(ctx, "alice", "model")
	if err != nil || len(items) != 1 || len(items[0].Versions) != 2 ||
		!reflect.DeepEqual(items[0].Versions[0].Import, &api.ArtifactImportState{Status: "failed", Error: failure, JobUID: "job-1"}) ||
		!reflect.DeepEqual(items[0].Versions[1].Import, &api.ArtifactImportState{Status: "imported", JobUID: "job-2"}) {
		t.Fatalf("listing = %+v, %v", items, err)
	}
	if imports, err = db.ArtifactImports(ctx); err != nil || len(imports) != 0 {
		t.Fatalf("finished imports stay queued: %+v, %v", imports, err)
	}

	// Publication and deletion wait for the import of each version to end.
	third, err := db.SaveJobArtifact(ctx, keyed("third", "job-3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, "alice", first.ArtifactID, 1, false, false); errorCode(err) != "CONFLICT" {
		t.Errorf("published a version whose import failed: %v", err)
	}
	if _, err := db.RequestPublication(ctx, "alice", first.ArtifactID, 3, false, false); errorCode(err) != "CONFLICT" {
		t.Errorf("published a version that is still importing: %v", err)
	}
	if err := db.DeleteArtifact(ctx, "alice", first.ArtifactID, false); errorCode(err) != "CONFLICT" {
		t.Errorf("deleted an artifact with an import in progress: %v", err)
	}
	if err := db.FinishArtifactImport(ctx, third.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if v, err := db.RequestPublication(ctx, "alice", first.ArtifactID, 2, false, false); err != nil || v.Status != "copying" {
		t.Fatalf("publication of an imported version = %+v, %v", v, err)
	}

	// Only the tenant that created an artifact adds versions to it, and a refused save leaves its key unused.
	if _, _, err := db.CreateArtifact(ctx, "bob", "group/lab", "dataset", "shared"); err != nil {
		t.Fatal(err)
	}
	refused := JobArtifactSave{TenantID: "alice", Key: "refused", JobUID: "job-4", Group: "lab", Owner: "group/lab", Type: "dataset", Name: "shared"}
	if _, err := db.SaveJobArtifact(ctx, refused); errorCode(err) != "FORBIDDEN" {
		t.Fatalf("save into another member's artifact = %v, want FORBIDDEN", err)
	}
	refused.Owner, refused.Type, refused.Name = "alice", "model", "weights"
	fourth, err := db.SaveJobArtifact(ctx, refused)
	if err != nil || fourth.Version != 4 {
		t.Fatalf("save with the key of a refused request = %+v, %v, want v4", fourth, err)
	}
	// A name belongs to one artifact, whatever type a later save names.
	dataset := keyed("dataset", "job-5")
	dataset.Type = "dataset"
	if _, err := db.SaveJobArtifact(ctx, dataset); errorCode(err) != "CONFLICT" {
		t.Fatalf("save of a dataset under a model's name = %v, want CONFLICT", err)
	}
	if err := db.FinishArtifactImport(ctx, fourth.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(ctx, second.ID, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteArtifact(ctx, "alice", first.ArtifactID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveJobArtifact(ctx, keyed("deleted", "job-6")); errorCode(err) != "CONFLICT" {
		t.Fatalf("save under the name of a deleted artifact = %v, want CONFLICT", err)
	}
}

// A delete that waits for the lock a save holds on an artifact must still see the import the save
// commits. It runs as a real race on PostgreSQL; SQLite serializes it on its single connection.
func TestDeleteArtifactWaitsForConcurrentSave(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	warmPool(ctx, t, db, 3)
	a, _, err := db.CreateArtifact(ctx, "alice", "alice", "model", "weights")
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.SaveJobArtifact(ctx, JobArtifactSave{TenantID: "alice", Key: "first", JobUID: "job-1", Owner: "alice", Type: "model", Name: "weights"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactImport(ctx, first.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	// Hold the artifact row as a save does, with its version and import allocated but not committed.
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	pending := api.ArtifactVersion{ID: uuid.NewString(), Owner: "alice", Name: "weights", Type: "model", Status: "private"}
	if err := db.saveJobArtifact(ctx, tx, &pending, JobArtifactSave{TenantID: "alice", Key: "second", JobUID: "job-2", Owner: "alice", Type: "model", Name: "weights"}); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- db.DeleteArtifact(ctx, "alice", a.ID, false) }()
	if db.postgres {
		// Only a statement after the lock takes a snapshot that includes what the save commits.
		for deadline := time.Now().Add(5 * time.Second); ; {
			var waiting int
			err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'UPDATE artifacts SET deleted=TRUE%'`).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the delete never waited for the artifact row")
			}
			time.Sleep(10 * time.Millisecond)
		}
	} else {
		time.Sleep(50 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; errorCode(err) != "CONFLICT" {
		t.Fatalf("delete while a save commits an import = %v, want CONFLICT", err)
	}
	if imports, err := db.ArtifactImports(ctx); err != nil || len(imports) != 1 || imports[0].ID != pending.ID {
		t.Fatalf("imports after the delete = %+v, %v, want the save's version %s", imports, err, pending.ID)
	}
	// The artifact survived: the next save is its version after the committed one.
	if v, err := db.SaveJobArtifact(ctx, JobArtifactSave{TenantID: "alice", Key: "third", JobUID: "job-3", Owner: "alice", Type: "model", Name: "weights"}); err != nil || v.Version != pending.Version+1 {
		t.Fatalf("save after the refused delete = %+v, %v, want v%d", v, err, pending.Version+1)
	}
}

// warmPool opens a connection per racing transaction beforehand. On a cold pool the second
// transaction only starts after the first has committed, and the two never overlap.
func warmPool(ctx context.Context, t *testing.T, db *Store, connections int) {
	t.Helper()
	var wg sync.WaitGroup
	for range connections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := db.db.PingContext(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestSaveJobArtifactConcurrentSaves(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	const saves = 12
	warmPool(ctx, t, db, saves)
	for _, race := range []struct {
		name, artifact, key string
		saves, versions     int
	}{
		{"same key, new artifact", "model-a", "one-key", saves, 1},
		{"same key, next version", "model-a", "two-key", saves, 2},
		{"distinct keys, new artifact", "model-b", "", 2, 2},
	} {
		t.Run(race.name, func(t *testing.T) {
			results := make([]api.ArtifactVersion, race.saves)
			failures := make([]error, race.saves)
			var wg sync.WaitGroup
			for i := range race.saves {
				wg.Add(1)
				go func() {
					defer wg.Done()
					key := race.key
					if key == "" {
						key = "key-" + string(rune('a'+i))
					}
					results[i], failures[i] = db.SaveJobArtifact(ctx, JobArtifactSave{
						TenantID: "alice", Key: key, JobUID: "job", Group: "lab", Owner: "alice", Type: "model", Name: race.artifact,
					})
				}()
			}
			wg.Wait()
			failed := false
			for i, err := range failures {
				if err != nil {
					t.Errorf("save %d: %v", i, err)
					failed = true
				}
			}
			if failed {
				return
			}
			if race.key != "" && slices.ContainsFunc(results[1:], func(v api.ArtifactVersion) bool { return v.ID != results[0].ID }) {
				t.Errorf("retries of one key stored several versions: %v", results)
			}
			items, err := db.Artifacts(ctx, "alice", "model")
			if err != nil {
				t.Fatal(err)
			}
			var versions []int
			for _, item := range items {
				if item.Name == race.artifact {
					for _, v := range item.Versions {
						versions = append(versions, v.Version)
					}
				}
			}
			if want := []int{1, 2}[:race.versions]; !slices.Equal(versions, want) {
				t.Errorf("%s ended with versions %v, want %v", race.artifact, versions, want)
			}
		})
	}
}
