package database

import (
	"context"
	"testing"
	"time"

	"github.com/acervinode/acervinode/internal/debrid"
)

// The watchdog errors a Managed download whose row has not changed for its
// timeout. Premiumize can hold an NZB at 0%, and any transfer at 99.9% while
// uploading it to cloud storage, for longer than that while working normally.
func TestRefreshFromProvider_ActivityKeepsAWorkingDownloadFromLookingStuck(t *testing.T) {
	for _, tc := range []struct {
		name       string
		state      string
		activities []string
		stuck      bool
	}{
		{"activity that changes", StateDownloading, []string{"1", "2"}, false},
		{"activity that never changes", StateDownloading, []string{"1", "1", "1"}, true},
		{"one sighting is only a baseline", StateDownloading, []string{"1"}, true},
		{"a provider that reports none", StateDownloading, []string{"", "", ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := openTestDB(t)
			long := time.Now().UTC().Add(-3 * time.Hour)
			d := &Download{ID: "d", Provider: "pm", ProviderDownloadID: "t", Kind: KindUsenet, Name: "n",
				State: tc.state, SizeBytes: 100, AddedAt: long, UpdatedAt: long, AddedVia: AddedViaArr}
			if err := db.InsertDownload(ctx, d); err != nil {
				t.Fatalf("InsertDownload() error = %v", err)
			}
			for _, activity := range tc.activities {
				row, err := db.GetDownloadByID(ctx, "d")
				if err != nil {
					t.Fatalf("GetDownloadByID() error = %v", err)
				}
				db.RefreshFromProvider(ctx, []*Download{row}, []debrid.DownloadStatus{
					{ID: "t", State: debrid.StateDownloading, SizeBytes: 100, Activity: activity},
				}, time.Now(), RefreshOptions{})
			}
			rows, err := db.ListStuckDownloads(ctx, time.Now().UTC().Add(-2*time.Hour))
			if err != nil {
				t.Fatalf("ListStuckDownloads() error = %v", err)
			}
			if got := len(rows) == 1; got != tc.stuck {
				t.Errorf("stuck = %v, want %v", got, tc.stuck)
			}
		})
	}
}
