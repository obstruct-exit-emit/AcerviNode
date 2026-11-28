package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/acervinode/acervinode/internal/database"
	"github.com/acervinode/acervinode/internal/debrid"
)

// folderProvider answers a folder link with the links inside it, as
// premiumize does for a Mega folder, and gives each of those its own id.
type folderProvider struct {
	*fakeProvider
	links []string
	fail  map[string]error
	added []string
}

func (f *folderProvider) AddLink(_ context.Context, link string, _ debrid.AddOptions) (debrid.ProviderDownloadID, error) {
	if link == "https://host.test/folder" {
		return "", &debrid.ContainerError{Links: f.links}
	}
	if err := f.fail[link]; err != nil {
		return "", err
	}
	f.added = append(f.added, link)
	return debrid.ProviderDownloadID("id-" + link), nil
}

func (f *folderProvider) Status(_ context.Context, id debrid.ProviderDownloadID) (debrid.DownloadStatus, error) {
	return debrid.DownloadStatus{ID: id, Name: string(id)[strings.LastIndex(string(id), "/")+1:], State: debrid.StateDownloading}, nil
}

func addFolder(t *testing.T, p *folderProvider) (*httptest.ResponseRecorder, *database.DB) {
	t.Helper()
	srv, db := newTestServerWithWebDownload(t, p.fakeProvider, nil)
	srv.registry.WebDL(testProviderName).Set(p)
	form := url.Values{"link": {"https://host.test/folder"}, "category": {"music"}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/downloads/webdl", strings.NewReader(form.Encode()))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec, db
}

func rows(t *testing.T, db *database.DB) map[string]*database.Download {
	t.Helper()
	all, err := db.ListDownloadsByProvider(context.Background(), testProviderName, database.KindWebDL)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	out := map[string]*database.Download{}
	for _, d := range all {
		out[d.Source] = d
	}
	return out
}

func TestAddWebDownload_FolderAddsOneDownloadPerLink(t *testing.T) {
	p := &folderProvider{fakeProvider: &fakeProvider{}, links: []string{"https://host.test/f/one.mp3", "https://host.test/f/two.mp3"}}
	rec, db := addFolder(t, p)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got["name"] != "one.mp3" || got["container_added"] != float64(2) || got["container_failed"] != nil {
		t.Errorf("response = %s", rec.Body.String())
	}
	all := rows(t, db)
	if len(all) != 2 {
		t.Fatalf("rows = %d, want 2", len(all))
	}
	// Each row keeps its own link, so Re-add resubmits that file alone.
	for _, link := range p.links {
		if d := all[link]; d == nil || d.Category != "music" || d.ProviderDownloadID != "id-"+link {
			t.Errorf("row for %s = %+v", link, d)
		}
	}
}

// A partial failure must be visible: the caller asked for the whole folder.
func TestAddWebDownload_FolderReportsWhatFailed(t *testing.T) {
	p := &folderProvider{fakeProvider: &fakeProvider{},
		links: []string{"https://host.test/f/a", "https://host.test/f/b", "https://host.test/f/c"},
		fail:  map[string]error{"https://host.test/f/b": errors.New("dead link")}}
	rec, db := addFolder(t, p)
	var got map[string]any
	json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusCreated || got["container_added"] != float64(2) || got["container_failed"] != float64(1) {
		t.Fatalf("status = %d, response = %s", rec.Code, rec.Body.String())
	}
	if msg, _ := got["container_error"].(string); !strings.Contains(msg, "dead link") {
		t.Errorf("container_error = %q", msg)
	}
	if n := len(rows(t, db)); n != 2 {
		t.Errorf("rows = %d, want 2", n)
	}
}

// Asking again after a rate limit only makes it worse.
func TestAddWebDownload_FolderStopsAtARateLimit(t *testing.T) {
	p := &folderProvider{fakeProvider: &fakeProvider{},
		links: []string{"https://host.test/f/a", "https://host.test/f/b", "https://host.test/f/c"},
		fail:  map[string]error{"https://host.test/f/b": fmt.Errorf("slow down: %w", debrid.ErrRateLimited)}}
	rec, _ := addFolder(t, p)
	var got map[string]any
	json.Unmarshal(rec.Body.Bytes(), &got)
	if len(p.added) != 1 || got["container_added"] != float64(1) || got["container_failed"] != float64(2) {
		t.Errorf("added %v, response = %s; want it to stop after the limit", p.added, rec.Body.String())
	}
}

func TestAddWebDownload_FolderNothingAddedIsAnError(t *testing.T) {
	p := &folderProvider{fakeProvider: &fakeProvider{}, links: []string{"https://host.test/f/a"},
		fail: map[string]error{"https://host.test/f/a": errors.New("dead link")}}
	rec, db := addFolder(t, p)
	if rec.Code != http.StatusBadGateway || len(rows(t, db)) != 0 {
		t.Errorf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestAddWebDownload_FolderTooLargeAddsNothing(t *testing.T) {
	p := &folderProvider{fakeProvider: &fakeProvider{}}
	for i := range maxContainerLinks + 1 {
		p.links = append(p.links, fmt.Sprintf("https://host.test/f/%d", i))
	}
	rec, db := addFolder(t, p)
	if rec.Code != http.StatusBadRequest || len(p.added) != 0 || len(rows(t, db)) != 0 {
		t.Errorf("status = %d, added %d, body = %s", rec.Code, len(p.added), rec.Body.String())
	}
}
