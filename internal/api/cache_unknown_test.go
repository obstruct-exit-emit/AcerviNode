package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acervinode/acervinode/internal/debrid"
)

// A provider that cannot check a link must not be reported as "not cached": the
// add form showed "will need a real download" for something nobody had asked.
func TestHandleCheckCached_ProviderThatCannotSayIsNotANo(t *testing.T) {
	unsupported := fmt.Errorf("no way to ask: %w", debrid.ErrCacheCheckUnsupported)
	for _, tc := range []struct {
		name, target    string
		provider        *fakeProvider
		wantUnsupported bool
	}{
		{"usenet", "/api/v1/downloads/usenet/check-cached?url=https://example.test/a.nzb", &fakeProvider{checkCachedErr: unsupported}, true},
		{"usenet that can", "/api/v1/downloads/usenet/check-cached?url=https://example.test/a.nzb", &fakeProvider{checkCachedResp: map[string]bool{}}, false},
		{"webdl", "/api/v1/downloads/webdl/check-cached?link=https://example.test/a.bin", &fakeProvider{checkCachedErr: unsupported}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *Server
			if tc.name == "webdl" {
				srv, _ = newTestServerWithWebDownload(t, tc.provider, nil)
			} else {
				srv, _ = newTestServer(t, nil, tc.provider, nil)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, authedRequest(http.MethodGet, tc.target))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got["cached"] != false {
				t.Errorf("cached = %v, want false", got["cached"])
			}
			if _, present := got["unsupported"]; present != tc.wantUnsupported {
				t.Errorf("body = %s, want unsupported present = %v", rec.Body.String(), tc.wantUnsupported)
			}
		})
	}
}
