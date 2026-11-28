package premiumize

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acervinode/acervinode/internal/debrid"
)

// Shapes observed live. directdl lists a cached torrent's files; asked about
// one that is not cached it just fails ("Error downloading this file.").
func previewServer(t *testing.T) (*Provider, *UsenetProvider, *WebDownloadProvider, *int) {
	t.Helper()
	direct := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cache/check":
			if r.FormValue("items[]") == hashA {
				io.WriteString(w, `{"status":"success","response":[true],"filename":["The Album"],"filesize":["300"]}`)
				return
			}
			io.WriteString(w, `{"status":"success","response":[false],"filename":[null],"filesize":[0]}`)
		case "/transfer/directdl":
			direct++
			if r.FormValue("src") != "magnet:?xt=urn:btih:"+hashA {
				io.WriteString(w, `{"status":"error","message":"unexpected src"}`)
				return
			}
			io.WriteString(w, `{"status":"success","content":[{"path":"The Album/01.mp3","size":100,"link":"https://cdn.invalid/1"},{"path":"The Album/02.mp3","size":200,"link":"https://cdn.invalid/2"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	tp, up, wp := NewProviders("pm", "key", WithBaseURL(srv.URL))
	return tp, up, wp, &direct
}

func TestTorrentInfo(t *testing.T) {
	tp, _, _, direct := previewServer(t)
	ctx := context.Background()

	got, err := tp.TorrentInfo(ctx, hashA)
	if err != nil {
		t.Fatalf("TorrentInfo() error = %v", err)
	}
	if got.Name != "The Album" || got.Hash != hashA || got.SizeBytes != 300 || got.Seeds != 0 {
		t.Errorf("TorrentInfo() = %+v", got)
	}
	if len(got.Files) != 2 || got.Files[1] != (debrid.TorrentInfoFile{Path: "The Album/02.mp3", SizeBytes: 200}) {
		t.Errorf("files = %+v", got.Files)
	}

	_, err = tp.TorrentInfo(ctx, hashB)
	if err == nil || !strings.Contains(err.Error(), "cached") {
		t.Errorf("uncached: err = %v, want it to say only cached torrents can be previewed", err)
	}
	if *direct != 1 {
		t.Errorf("directdl called %d times, want only for the cached one", *direct)
	}
}

// cache/check answered "not cached" for every NZB and web link tried,
// including ones this account had already downloaded, so no claim is made.
func TestCheckCached_LinksCannotBeChecked(t *testing.T) {
	_, up, wp, _ := previewServer(t)
	for name, check := range map[string]func(context.Context, []string) (map[string]bool, error){
		"usenet": up.CheckCached, "webdl": wp.CheckCached,
	} {
		if _, err := check(context.Background(), []string{"md5"}); !errors.Is(err, debrid.ErrCacheCheckUnsupported) {
			t.Errorf("%s: err = %v, want ErrCacheCheckUnsupported", name, err)
		}
	}
}
