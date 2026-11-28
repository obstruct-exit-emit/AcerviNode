package premiumize

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acervinode/acervinode/internal/debrid"
)

const (
	hashA = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
	hashB = "08ada5a7a6183aae1e09d831df6748d566095a10"
)

// listing mirrors shapes observed live: progress and message null when
// finished, no size, no hash and no type anywhere.
const listing = `{"status":"success","transfers":[
 {"id":"magnet","name":"Big Buck Bunny","status":"finished","progress":null,"message":null,"folder_id":"top","file_id":null},
 {"id":"upload","name":"Sintel.iso","status":"finished","progress":null,"message":null,"folder_id":null,"file_id":"solo"},
 {"id":"running","name":"Foo","status":"running","progress":0,"message":"1.50 MB/s from 36 peers, 0 Bytes of 0 Bytes, unknown left","folder_id":null,"file_id":null},
 {"id":"nzb","name":"Some.Release.nzb","status":"error","progress":null,"message":"Download failed - Not on your server(s)  ","folder_id":null,"file_id":null},
 {"id":"web","name":"1Mb.dat","status":"queued","progress":0,"message":null,"folder_id":null,"file_id":null}
]}`

type fake struct {
	srcCalls, listCalls atomic.Int32
	srcStatus           atomic.Int32 // non-zero: /job/src answers with this
	uploaded            atomic.Value
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer key" || r.URL.Query().Has("apikey") {
		io.WriteString(w, `{"status":"error","message":"Not logged in.","code":"authentication_failed"}`)
		return
	}
	id := r.URL.Query().Get("id")
	switch r.URL.Path {
	case "/transfer/list":
		f.listCalls.Add(1)
		io.WriteString(w, listing)
	case "/job/src":
		f.srcCalls.Add(1)
		if s := f.srcStatus.Load(); s != 0 {
			w.WriteHeader(int(s))
			return
		}
		switch id {
		case "magnet":
			w.Header().Set("Location", "magnet:?xt=urn:btih:"+strings.ToUpper(hashA)+"&dn=Big+Buck+Bunny")
			w.WriteHeader(http.StatusFound)
		case "running":
			w.Header().Set("Location", "magnet:?xt=urn:btih:"+hashA+"&dn=Real+Name")
			w.WriteHeader(http.StatusFound)
		case "upload":
			w.Header().Set("Content-Disposition", `attachment; filename="`+hashB+`.torrent?X-Amz-Expires=1&X-Amz-Signature=ab"`)
		case "nzb":
			w.Header().Set("Content-Disposition", `attachment; filename="82e8.nzb?X-Amz-Expires=1"`)
			io.WriteString(w, "<nzb>seen and listed</nzb>")
		case "web":
			w.Header().Set("Content-Disposition", `attachment; filename="1Mb.dat"`)
			w.Header().Set("Location", "https://example.invalid/1Mb.dat")
			w.WriteHeader(http.StatusFound)
		}
	case "/folder/list":
		if id == "top" {
			io.WriteString(w, `{"status":"success","content":[{"id":"a","name":"movie.mp4","type":"file","size":100},{"id":"sub","name":"Subs","type":"folder"}]}`)
			return
		}
		io.WriteString(w, `{"status":"success","content":[{"id":"b","name":"en.srt","type":"file","size":5}]}`)
	case "/item/details":
		if id == "solo" {
			io.WriteString(w, `{"status":"success","name":"Sintel.iso","size":700,"link":"https://cdn.invalid/Sintel.iso"}`)
			return
		}
		io.WriteString(w, `{"status":"error","message":"File not found or not your file","code":"transient_error"}`)
	case "/transfer/create":
		file, header, err := r.FormFile("src")
		if err == nil {
			data, _ := io.ReadAll(file)
			file.Close()
			f.uploaded.Store(header.Filename)
			if strings.Contains(string(data), "seen") {
				io.WriteString(w, `{"status":"error","message":"You have already added this nzb file.","code":"transient_error"}`)
				return
			}
		}
		// A folder link answers with the links inside it and creates nothing.
		switch r.FormValue("src") {
		case "https://host.invalid/folder/one":
			io.WriteString(w, `{"status":"success","type":"container","content":["https://host.invalid/folder/one/file/a"]}`)
		case "https://host.invalid/folder/two":
			io.WriteString(w, `{"status":"success","type":"container","content":["https://host.invalid/a","https://host.invalid/b"]}`)
		case "https://host.invalid/folder/nested":
			io.WriteString(w, `{"status":"success","type":"container","content":["https://host.invalid/folder/nested"]}`)
		case "https://host.invalid/folder/one/file/a":
			io.WriteString(w, `{"status":"success","id":"inner","name":"a.rar","type":"directlink"}`)
		default:
			io.WriteString(w, `{"status":"success","id":"new","name":"x","type":"torrent"}`)
		}
	case "/cache/check":
		io.WriteString(w, `{"status":"success","response":[true,false],"filename":["x",null],"filesize":["1",0]}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func setup(t *testing.T) (*fake, *Provider, *UsenetProvider, *WebDownloadProvider) {
	t.Helper()
	f := &fake{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tp, up, wp := NewProviders("pm", "key", WithBaseURL(srv.URL))
	return f, tp, up, wp
}

func byID(t *testing.T, list []debrid.DownloadStatus, err error) map[debrid.ProviderDownloadID]debrid.DownloadStatus {
	t.Helper()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	out := map[debrid.ProviderDownloadID]debrid.DownloadStatus{}
	for _, s := range list {
		out[s.ID] = s
	}
	return out
}

func TestList_SplitsTheOneTransferListByKind(t *testing.T) {
	f, tp, up, wp := setup(t)
	ctx := context.Background()

	l, err := tp.List(ctx)
	torrents := byID(t, l, err)
	l, err = up.List(ctx)
	usenet := byID(t, l, err)
	l, err = wp.List(ctx)
	web := byID(t, l, err)

	if len(torrents) != 3 || len(usenet) != 1 || len(web) != 1 {
		t.Fatalf("got %d torrent, %d usenet, %d web; want 3, 1, 1", len(torrents), len(usenet), len(web))
	}
	if got := f.srcCalls.Load(); got != 5 {
		t.Errorf("/job/src called %d times over three listings, want once per transfer", got)
	}

	m := torrents["magnet"]
	if m.Hash != hashA || m.State != debrid.StateCompleted || m.Progress != 1 || m.SizeBytes != 105 {
		t.Errorf("finished magnet = %+v, want hash, completed, progress 1, size summed over nested folders", m)
	}
	if u := torrents["upload"]; u.Hash != hashB || u.SizeBytes != 700 {
		t.Errorf("uploaded single-file torrent = %+v, want its hash and the file's size", u)
	}
	r := torrents["running"]
	if r.Name != "Real Name" || r.State != debrid.StateDownloading || r.Seeders != 36 || r.DownloadSpeedBytes != 3<<19 {
		t.Errorf("running torrent = %+v, want the placeholder name replaced and speed/peers parsed", r)
	}
	n := usenet["nzb"]
	if n.Name != "Some.Release" || n.State != debrid.StateError || n.RawState != "Download failed - Not on your server(s)" {
		t.Errorf("failed nzb = %+v, want extension stripped and the provider's reason", n)
	}
	if web["web"].State != debrid.StateQueued {
		t.Errorf("web = %+v, want queued", web["web"])
	}
}

// Leaving transfers out of a listing reads as their having vanished, so a
// failure to classify them must fail the listing instead.
func TestList_FailsWhenSourcesCannotBeRead(t *testing.T) {
	f, tp, _, _ := setup(t)
	f.srcStatus.Store(http.StatusTooManyRequests)
	// A 429 carries no source headers, so it surfaces as an APIError.
	_, err := tp.List(context.Background())
	if !errors.Is(err, debrid.ErrRateLimited) {
		t.Fatalf("List() error = %v, want ErrRateLimited", err)
	}
}

func TestFiles(t *testing.T) {
	_, tp, _, _ := setup(t)
	ctx := context.Background()

	files, err := tp.Files(ctx, "magnet")
	if err != nil {
		t.Fatalf("Files() error = %v", err)
	}
	want := []debrid.DownloadFile{{ProviderFileID: "a", Path: "movie.mp4", SizeBytes: 100}, {ProviderFileID: "b", Path: "Subs/en.srt", SizeBytes: 5}}
	if len(files) != 2 || files[0] != want[0] || files[1] != want[1] {
		t.Errorf("Files() = %+v, want %+v", files, want)
	}

	files, err = tp.Files(ctx, "upload")
	if err != nil || len(files) != 1 || files[0] != (debrid.DownloadFile{ProviderFileID: "solo", Path: "Sintel.iso", SizeBytes: 700}) {
		t.Errorf("single-file Files() = %+v, %v", files, err)
	}

	if files, err = tp.Files(ctx, "running"); err != nil || len(files) != 0 {
		t.Errorf("unfinished Files() = %+v, %v, want none", files, err)
	}
}

func TestStatus_SharesOneListing(t *testing.T) {
	f, tp, _, _ := setup(t)
	for range 3 {
		if _, err := tp.Status(context.Background(), "running"); err != nil {
			t.Fatalf("Status() error = %v", err)
		}
	}
	if got := f.listCalls.Load(); got != 1 {
		t.Errorf("transfer/list called %d times, want 1", got)
	}
}

func TestAddNZBFile_NamesTheUploadAfterTheJob(t *testing.T) {
	f, _, up, _ := setup(t)
	if _, err := up.AddNZBFile(context.Background(), "raw.nzb", []byte("<nzb/>"), debrid.AddOptions{Name: "Job.Name"}); err != nil {
		t.Fatalf("AddNZBFile() error = %v", err)
	}
	if got := f.uploaded.Load(); got != "Job.Name.nzb" {
		t.Errorf("uploaded as %v, want Job.Name.nzb", got)
	}
}

// A Mega folder link comes back as a "container". With one file inside, that
// file is what was asked for. With several there is only one id to return, so
// the links are handed back for the caller to add one by one.
func TestAddLink_Folder(t *testing.T) {
	_, _, _, wp := setup(t)
	ctx := context.Background()

	id, err := wp.AddLink(ctx, "https://host.invalid/folder/one", debrid.AddOptions{})
	if err != nil || id != "inner" {
		t.Errorf("one-file folder: id = %q, err = %v, want the file's transfer", id, err)
	}
	_, err = wp.AddLink(ctx, "https://host.invalid/folder/two", debrid.AddOptions{})
	var container *debrid.ContainerError
	if !errors.As(err, &container) || len(container.Links) != 2 || container.Links[1] != "https://host.invalid/b" {
		t.Errorf("two-file folder: err = %v, want a ContainerError with both links", err)
	}
	if _, err = wp.AddLink(ctx, "https://host.invalid/folder/nested", debrid.AddOptions{}); err == nil {
		t.Error("a folder that only leads to a folder: err = nil, want a refusal")
	}
}

// Premiumize can refuse an NZB whose exact contents it has had before, even
// under another name and even after the transfer is deleted. A listed copy is
// handed back, as a repeated torrent add is; otherwise the refusal says why.
func TestAddNZBFile_AlreadyAdded(t *testing.T) {
	_, _, up, _ := setup(t)
	ctx := context.Background()

	id, err := up.AddNZBFile(ctx, "again.nzb", []byte("<nzb>seen and listed</nzb>"), debrid.AddOptions{})
	if err != nil || id != "nzb" {
		t.Errorf("listed copy: id = %q, err = %v, want the existing transfer", id, err)
	}

	_, err = up.AddNZBFile(ctx, "gone.nzb", []byte("<nzb>seen then deleted</nzb>"), debrid.AddOptions{})
	if err == nil || !strings.Contains(err.Error(), "refuses to add it again") {
		t.Errorf("deleted copy: err = %v, want an explanation", err)
	}
}

func TestCheckCached(t *testing.T) {
	_, tp, _, _ := setup(t)
	got, err := tp.CheckCached(context.Background(), []string{hashA, hashB})
	if err != nil || !got[hashA] || got[hashB] {
		t.Errorf("CheckCached() = %v, %v", got, err)
	}
}

func TestErrorEnvelopeOn200(t *testing.T) {
	srv := httptest.NewServer(&fake{})
	t.Cleanup(srv.Close)
	tp, _, _ := NewProviders("pm", "wrong", WithBaseURL(srv.URL))
	_, err := tp.List(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "authentication_failed" {
		t.Fatalf("error = %v, want the authentication_failed APIError", err)
	}
}

// The native add passes the link itself as the job name. Used as is, the
// upload, the download and its folder were all named after the link, with an
// indexer's API key in it.
func TestAddNZBURL_NeverNamesTheJobAfterTheLink(t *testing.T) {
	nzbs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" {
			w.Header().Set("Content-Disposition", `attachment; filename="Some.Release.S01E01.nzb"`)
		}
		io.WriteString(w, `<?xml version="1.0"?><nzb></nzb>`)
	}))
	t.Cleanup(nzbs.Close)

	for _, tc := range []struct{ link, name, want string }{
		// Named by the server, as indexers and Prowlarr do.
		{nzbs.URL + "/api?t=get&apikey=SECRET", "link", "Some.Release.S01E01.nzb"},
		// Otherwise by the path, without the query.
		{nzbs.URL + "/files/Other.Release.nzb?apikey=SECRET", "link", "Other.Release.nzb"},
		{nzbs.URL + "/files/Other.Release.nzb?apikey=SECRET", "", "Other.Release.nzb"},
		// A real name is still honoured.
		{nzbs.URL + "/api?apikey=SECRET", "Chosen.Name", "Chosen.Name.nzb"},
	} {
		f, _, up, _ := setup(t)
		opts := debrid.AddOptions{Name: tc.name}
		if tc.name == "link" {
			opts.Name = tc.link
		}
		if _, err := up.AddNZBURL(context.Background(), tc.link, opts); err != nil {
			t.Fatalf("AddNZBURL(%s) error = %v", tc.link, err)
		}
		if got := f.uploaded.Load(); got != tc.want {
			t.Errorf("link %s, name %q: uploaded as %v, want %s", tc.link, opts.Name, got, tc.want)
		}
	}
}

func TestErrorsNeverQuoteTheURL(t *testing.T) {
	_, up, _ := func() (*Provider, *UsenetProvider, *WebDownloadProvider) {
		return NewProviders("pm", "key", WithBaseURL("http://127.0.0.1:1"), WithRequestTimeout(time.Second))
	}()
	_, err := up.AddNZBURL(context.Background(), "http://127.0.0.1:1/api?apikey=SECRET", debrid.AddOptions{})
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("AddNZBURL() error = %v, want an error without the link", err)
	}
}

func TestNormalizeHash(t *testing.T) {
	// The same 20 bytes in base32 and hex.
	if got := normalizeHash("3WBFL3G4PSSV7MF37AJSHWDQMLNR63I4"); got != hashA {
		t.Errorf("base32 = %q, want %q", got, hashA)
	}
	if got := normalizeHash("nonsense"); got != "" {
		t.Errorf("garbage = %q, want empty", got)
	}
}
