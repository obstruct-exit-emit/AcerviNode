package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func bstr(s string) string { return strconv.Itoa(len(s)) + ":" + s }

// When the provider cannot say yet what it added, an uploaded .torrent is named
// after the torrent itself, as qBittorrent does, not after the uploaded file.
// (TestHandleAddTorrent_File pins the file's name for bytes that are no torrent.)
func TestHandleAddTorrent_FileFallbackIsTheTorrentsOwnName(t *testing.T) {
	provider := &fakeProvider{addID: "999", statusErr: errors.New("not indexed yet")}
	srv, _ := newTestServer(t, provider, nil, nil)

	data := []byte("d" + bstr("announce") + bstr("http://tracker.invalid/announce") + bstr("info") + "d" +
		bstr("length") + "i1e" + bstr("name") + bstr("Laserguns") + bstr("piece length") + "i16384e" +
		bstr("pieces") + bstr(strings.Repeat("\x00", 20)) + "ee")
	req := multipartRequest(t, "/api/v1/downloads/torrent", map[string]string{"category": "tv"}, "file", "Laserguns_archive.torrent", data)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201, body=%s", rec.Code, rec.Body.String())
	}
	var got downloadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Name != "Laserguns" {
		t.Errorf("name = %q, want the torrent's own name", got.Name)
	}
}
