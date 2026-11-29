package importer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acervinode/acervinode/internal/database"
	"github.com/acervinode/acervinode/internal/debrid"
)

// groupingProvider makes one download out of several listed items, the way
// Premiumize imports a Mega folder: the id "grp:a,b" stands for items a and b.
type groupingProvider struct {
	*fakeProvider
	group    debrid.DownloadStatus
	groupErr error
}

func (g *groupingProvider) Members(id debrid.ProviderDownloadID) []debrid.ProviderDownloadID {
	rest, ok := strings.CutPrefix(string(id), "grp:")
	if !ok {
		return nil
	}
	var out []debrid.ProviderDownloadID
	for _, m := range strings.Split(rest, ",") {
		out = append(out, debrid.ProviderDownloadID(m))
	}
	return out
}

func (g *groupingProvider) Status(ctx context.Context, id debrid.ProviderDownloadID) (debrid.DownloadStatus, error) {
	if g.Members(id) == nil {
		return g.fakeProvider.Status(ctx, id)
	}
	if g.groupErr != nil {
		return debrid.DownloadStatus{}, g.groupErr
	}
	return g.group, nil
}

func groupingSetup(t *testing.T, p *groupingProvider) (*database.DB, *Importer) {
	t.Helper()
	db := openTestDB(t)
	r := debrid.NewRegistry()
	wd := debrid.NewDynamicWebDownloadProvider(fakeProviderName)
	wd.Set(p)
	r.Register(fakeProviderName, nil, nil, wd)
	// An established instance whose account has been looked at before, so an
	// unknown item is adopted rather than recorded as pre-existing.
	if err := db.SeedDiscoveryBaseline(context.Background(), fakeProviderName, database.KindWebDL, nil); err != nil {
		t.Fatalf("SeedDiscoveryBaseline() error = %v", err)
	}
	return db, New(db, r, t.TempDir(), time.Second, 3)
}

func webRows(t *testing.T, db *database.DB) map[string]*database.Download {
	t.Helper()
	rows, err := db.ListDownloadsByProvider(context.Background(), fakeProviderName, database.KindWebDL)
	if err != nil {
		t.Fatalf("ListDownloadsByProvider() error = %v", err)
	}
	out := map[string]*database.Download{}
	for _, d := range rows {
		out[d.ProviderDownloadID] = d
	}
	return out
}

func listing(ids ...string) []debrid.DownloadStatus {
	var out []debrid.DownloadStatus
	for _, id := range ids {
		out = append(out, debrid.DownloadStatus{ID: debrid.ProviderDownloadID(id), Name: id, State: debrid.StateDownloading})
	}
	return out
}

func TestTick_GroupedDownloadIsRefreshedAndItsItemsNotAdopted(t *testing.T) {
	ctx := context.Background()
	p := &groupingProvider{
		fakeProvider: &fakeProvider{statuses: listing("a", "b", "unrelated")},
		group:        debrid.DownloadStatus{ID: "grp:a,b", Name: "test", State: debrid.StateDownloading, Progress: 0.5, SizeBytes: 300},
	}
	db, im := groupingSetup(t, p)
	if err := db.InsertDownload(ctx, &database.Download{ID: "row", Provider: fakeProviderName, ProviderDownloadID: "grp:a,b",
		Kind: database.KindWebDL, Name: "test", State: database.StateQueued, AddedVia: database.AddedViaManual}); err != nil {
		t.Fatalf("InsertDownload() error = %v", err)
	}
	if err := im.Tick(ctx); err != nil {
		t.Fatalf("Tick() error = %v", err)
	}
	rows := webRows(t, db)
	if g := rows["grp:a,b"]; g == nil || g.Progress != 0.5 || g.SizeBytes != 300 || g.State != database.StateDownloading {
		t.Errorf("group row = %+v, want it refreshed from the group's own status", g)
	}
	if rows["a"] != nil || rows["b"] != nil {
		t.Error("a folder's items were adopted as downloads of their own")
	}
	if rows["unrelated"] == nil {
		t.Error("an unrelated new item was not adopted; discovery should be untouched")
	}
}

// A group whose status cannot be had must not be read as vanished.
func TestTick_GroupedDownloadWithoutAStatusIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	p := &groupingProvider{
		fakeProvider: &fakeProvider{statuses: listing("a", "b")},
		groupErr:     errors.New("cannot say right now"),
	}
	db, im := groupingSetup(t, p)
	if err := db.InsertDownload(ctx, &database.Download{ID: "row", Provider: fakeProviderName, ProviderDownloadID: "grp:a,b",
		Kind: database.KindWebDL, Name: "test", State: database.StateDownloading, AddedVia: database.AddedViaManual}); err != nil {
		t.Fatalf("InsertDownload() error = %v", err)
	}
	// Enough ticks for the listing to be trusted and a missing row flagged.
	for range 8 {
		if err := im.Tick(ctx); err != nil {
			t.Fatalf("Tick() error = %v", err)
		}
	}
	g := webRows(t, db)["grp:a,b"]
	if g == nil || g.State != database.StateDownloading || g.MissingCount != 0 {
		t.Errorf("group row = %+v, want it untouched", g)
	}
}

// Deleting a group's row leaves its items listed for a moment. They must not
// come back as new downloads.
func TestTick_ItemsOfADeletedGroupAreNotAdopted(t *testing.T) {
	ctx := context.Background()
	p := &groupingProvider{fakeProvider: &fakeProvider{statuses: listing("a", "b")}}
	db, im := groupingSetup(t, p)
	if err := db.RecordDeletedDownload(ctx, fakeProviderName, database.KindWebDL, "grp:a,b", true); err != nil {
		t.Fatalf("RecordDeletedDownload() error = %v", err)
	}
	if err := im.Tick(ctx); err != nil {
		t.Fatalf("Tick() error = %v", err)
	}
	if rows := webRows(t, db); len(rows) != 0 {
		t.Errorf("rows = %v, want none", rows)
	}
}
