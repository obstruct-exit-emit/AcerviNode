package qbittorrent

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/acervinode/acervinode/internal/database"
)

func bstr(s string) string { return strconv.Itoa(len(s)) + ":" + s }

// When the provider cannot say yet what it added, an *arr's .torrent upload is
// named after the torrent itself, as qBittorrent does. It used to be named after
// its infohash, and since the shim already knows that hash, no later poll ever
// renamed it: the hash became the download's folder on disk.
func TestHandleAdd_TorrentFileFallbackIsTheTorrentsOwnName(t *testing.T) {
	db, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("database.Open() error = %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p := newFakeProvider()
	p.statusUnavailable = true
	ts := httptest.NewServer(NewServer(testRegistry(p), db, staticAPIKey("test-api-key")))
	t.Cleanup(ts.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New() error = %v", err)
	}
	client := &http.Client{Jar: jar}

	loginResp, err := client.PostForm(ts.URL+"/api/v2/auth/login", url.Values{
		"username": {"admin"}, "password": {"test-api-key"},
	})
	if err != nil {
		t.Fatalf("login error = %v", err)
	}
	loginResp.Body.Close()

	data := []byte("d" + bstr("announce") + bstr("http://tracker.invalid/announce") + bstr("info") + "d" +
		bstr("length") + "i1e" + bstr("name") + bstr("Some.Show.S01E01.1080p") + bstr("piece length") + "i16384e" +
		bstr("pieces") + bstr(strings.Repeat("\x00", 20)) + "ee")
	resp := postTorrentFile(t, client, ts.URL+"/api/v2/torrents/add", "torrents", data, map[string]string{"category": "tv-sonarr"})
	if b := readBody(t, resp); resp.StatusCode != http.StatusOK || b != "Ok." {
		t.Fatalf("add status=%d body=%q, want 200 Ok.", resp.StatusCode, b)
	}
	items := getTorrentInfo(t, client, ts.URL)
	if len(items) != 1 || items[0].Name != "Some.Show.S01E01.1080p" {
		t.Fatalf("info after add = %+v, want one item named after the torrent", items)
	}
}
