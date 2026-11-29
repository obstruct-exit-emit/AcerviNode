package premiumize

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acervinode/acervinode/internal/debrid"
)

func bstr(s string) string { return strconv.Itoa(len(s)) + ":" + s }

// torrentNamed is a minimal .torrent whose info dictionary is named name.
func torrentNamed(name string) []byte {
	return []byte("d" + bstr("announce") + bstr("http://tracker.invalid/announce") + bstr("info") + "d" +
		bstr("length") + "i1e" + bstr("name") + bstr(name) + bstr("piece length") + "i16384e" +
		bstr("pieces") + bstr(strings.Repeat("\x00", 20)) + "ee")
}

// uploadServer answers as Premiumize did live (2026-11-28) for an uploaded
// .torrent it had to download: listed under the uploaded file's name while
// running, and under the torrent's own name once finished.
func uploadServer(t *testing.T, finished *atomic.Bool) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/transfer/create":
			io.WriteString(w, `{"status":"success","id":"up","name":"Laserguns_archive.torrent","type":"torrent"}`)
		case "/transfer/list":
			if finished.Load() {
				io.WriteString(w, `{"status":"success","transfers":[{"id":"up","name":"Laserguns","status":"finished","progress":null,"message":null,"folder_id":"f","file_id":null}]}`)
				return
			}
			io.WriteString(w, `{"status":"success","transfers":[{"id":"up","name":"Laserguns_archive.torrent","status":"running","progress":0.1,"message":"","folder_id":null,"file_id":null}]}`)
		case "/job/src":
			w.Header().Set("Content-Disposition", `attachment; filename="`+hashB+`.torrent?X-Amz-Expires=1"`)
		case "/folder/list":
			io.WriteString(w, `{"status":"success","content":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	tp, _, _ := NewProviders("pm", "key", WithBaseURL(srv.URL))
	return tp
}

// The first name stored becomes the download's folder on disk, so an uploaded
// .torrent must be reported under its own name from the start, not the file's.
func TestAddTorrentFile_NamedAfterTheTorrentNotTheUploadedFile(t *testing.T) {
	var finished atomic.Bool
	tp := uploadServer(t, &finished)
	ctx := context.Background()

	id, err := tp.AddTorrentFile(ctx, "Laserguns_archive.torrent", torrentNamed("Laserguns"), debrid.AddOptions{Name: "Laserguns_archive.torrent"})
	if err != nil {
		t.Fatalf("AddTorrentFile() error = %v", err)
	}
	if st, err := tp.Status(ctx, id); err != nil || st.Name != "Laserguns" {
		t.Errorf("Status() while downloading = %q, %v; want the torrent's own name", st.Name, err)
	}
	list, err := tp.List(ctx)
	if got := byID(t, list, err)[id].Name; got != "Laserguns" {
		t.Errorf("List() while downloading names it %q, want the torrent's own name", got)
	}

	// Once finished Premiumize uses the torrent's name too, and nothing more is
	// kept for the upload.
	finished.Store(true)
	tp.c.forgetListing()
	if st, err := tp.Status(ctx, id); err != nil || st.Name != "Laserguns" {
		t.Errorf("Status() once finished = %q, %v; want Laserguns", st.Name, err)
	}
	tp.c.cache.mu.Lock()
	kept := len(tp.c.cache.uploads)
	tp.c.cache.mu.Unlock()
	if kept != 0 {
		t.Errorf("%d upload names still kept after the transfer finished, want none", kept)
	}
}

// A file that cannot be read as a torrent leaves Premiumize's own name alone.
func TestAddTorrentFile_UnreadableFileKeepsPremiumizesName(t *testing.T) {
	var finished atomic.Bool
	tp := uploadServer(t, &finished)
	ctx := context.Background()

	id, err := tp.AddTorrentFile(ctx, "Laserguns_archive.torrent", []byte("not a torrent"), debrid.AddOptions{})
	if err != nil {
		t.Fatalf("AddTorrentFile() error = %v", err)
	}
	if st, err := tp.Status(ctx, id); err != nil || st.Name != "Laserguns_archive.torrent" {
		t.Errorf("Status() = %q, %v; want Premiumize's own name", st.Name, err)
	}
	tp.c.cache.mu.Lock()
	kept := len(tp.c.cache.uploads)
	tp.c.cache.mu.Unlock()
	if kept != 0 {
		t.Errorf("%d upload names kept for a file that is no torrent, want none", kept)
	}
}
