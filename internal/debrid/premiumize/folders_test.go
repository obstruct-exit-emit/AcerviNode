package premiumize

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/acervinode/acervinode/internal/debrid"
	"github.com/acervinode/acervinode/internal/mega"
	"github.com/acervinode/acervinode/internal/mega/megatest"
)

// The folder used to test this live: two files at the top, an empty one in a
// subfolder.
var megaTree = []megatest.Node{
	{Handle: "RootN0de", Parent: "owner", Folder: true, Name: "test"},
	{Handle: "SubF0ldr", Parent: "RootN0de", Folder: true, Name: "sub folder"},
	{Handle: "TxtF1le0", Parent: "SubF0ldr", Name: "sub folder test.txt"},
	{Handle: "IsoF1le0", Parent: "RootN0de", Name: "ubuntu.torrent", Size: 311682},
	{Handle: "CdF1le00", Parent: "RootN0de", Name: "wired-cd.torrent", Size: 18995},
}

type cloudFolder struct{ name, parent string }

type cloudFile struct {
	name, folder string
	size         int64
}

type cloudTransfer struct {
	id, name, status, folder, message, fileID, src string
	progress                                       *float64
}

// fakeCloud is enough of a Premiumize account to import into: folders, files
// and transfers, behaving as observed live.
type fakeCloud struct {
	mu        sync.Mutex
	next      int
	folders   map[string]cloudFolder
	files     map[string]cloudFile
	transfers []*cloudTransfer
	names     map[string]string // source link -> what Premiumize calls the transfer
	held      map[string]string // source link -> a transfer the account already has
	failSrc   string

	creates []url.Values
	pastes  []url.Values
	zips    []url.Values
	deleted []string
}

func (f *fakeCloud) newID(prefix string) string {
	f.next++
	return fmt.Sprintf("%s%d", prefix, f.next)
}

func (f *fakeCloud) transfer(id string) *cloudTransfer {
	for _, t := range f.transfers {
		if t.id == id {
			return t
		}
	}
	return nil
}

// finish has Premiumize complete a transfer: its file appears in its folder.
func (f *fakeCloud) finish(id string, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.transfer(id)
	t.status, t.progress, t.message = "finished", nil, ""
	t.fileID = f.newID("file")
	f.files[t.fileID] = cloudFile{name: t.name, folder: t.folder, size: size}
}

func (f *fakeCloud) deleteFolder(id string) {
	delete(f.folders, id)
	for fid, file := range f.files {
		if file.folder == id {
			delete(f.files, fid)
		}
	}
	for sub, folder := range f.folders {
		if folder.parent == id {
			f.deleteFolder(sub)
		}
	}
}

func (f *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ParseForm()
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	fail := func(msg string) { reply(map[string]any{"status": "error", "message": msg, "code": "transient_error"}) }
	id := r.FormValue("id")
	switch r.URL.Path {
	case "/transfer/list":
		var out []map[string]any
		for _, t := range f.transfers {
			var file any
			if t.fileID != "" {
				file = t.fileID
			}
			out = append(out, map[string]any{"id": t.id, "name": t.name, "status": t.status, "progress": t.progress,
				"message": t.message, "folder_id": nil, "file_id": file})
		}
		reply(map[string]any{"status": "success", "transfers": out})
	case "/folder/create":
		// Observed live: one name per place.
		for _, existing := range f.folders {
			if existing.name == r.FormValue("name") && existing.parent == r.FormValue("parent_id") {
				fail("This folder already exists.")
				return
			}
		}
		fid := f.newID("folder")
		f.folders[fid] = cloudFolder{name: r.FormValue("name"), parent: r.FormValue("parent_id")}
		reply(map[string]any{"status": "success", "id": fid})
	case "/transfer/create":
		f.creates = append(f.creates, r.Form)
		src := r.FormValue("src")
		if src == f.failSrc {
			fail("This host or link is not supported")
			return
		}
		if existing, ok := f.held[src]; ok {
			reply(map[string]any{"status": "success", "id": existing, "type": "directlink"})
			return
		}
		// Observed live: a link already held hands back its transfer.
		for _, t := range f.transfers {
			if t.src == src {
				reply(map[string]any{"status": "success", "id": t.id, "type": "directlink"})
				return
			}
		}
		t := &cloudTransfer{id: f.newID("t"), name: f.names[src], status: "running", folder: r.FormValue("folder_id"), src: src}
		f.transfers = append(f.transfers, t)
		reply(map[string]any{"status": "success", "id": t.id, "name": t.name, "type": "directlink"})
	case "/folder/list":
		folder, ok := f.folders[id]
		if !ok {
			fail("Folder not found or not owned by user.")
			return
		}
		var content []map[string]any
		for sid, sub := range f.folders {
			if sub.parent == id {
				content = append(content, map[string]any{"id": sid, "name": sub.name, "type": "folder"})
			}
		}
		for fid, file := range f.files {
			if file.folder == id {
				content = append(content, map[string]any{"id": fid, "name": file.name, "type": "file", "size": file.size})
			}
		}
		reply(map[string]any{"status": "success", "name": folder.name, "content": content})
	case "/item/details":
		file, ok := f.files[id]
		if !ok {
			fail("File not found or not your file")
			return
		}
		reply(map[string]any{"status": "success", "id": id, "name": file.name, "size": file.size, "folder_id": file.folder, "link": "https://cdn.invalid/" + id})
	case "/folder/paste":
		f.pastes = append(f.pastes, r.Form)
		for _, fid := range r.Form["files[]"] {
			file := f.files[fid]
			file.folder = id
			f.files[fid] = file
		}
		reply(map[string]any{"status": "success"})
	case "/transfer/delete":
		f.deleted = append(f.deleted, "transfer "+id)
		t := f.transfer(id)
		if t == nil {
			fail("An unknown error occurred.")
			return
		}
		delete(f.files, t.fileID)
		f.transfers = slices.DeleteFunc(f.transfers, func(x *cloudTransfer) bool { return x.id == id })
		reply(map[string]any{"status": "success"})
	case "/folder/delete":
		f.deleted = append(f.deleted, "folder "+id)
		f.deleteFolder(id)
		reply(map[string]any{"status": "success"})
	case "/zip/generate":
		f.zips = append(f.zips, r.Form)
		reply(map[string]any{"status": "success", "location": "https://zip.invalid/test.zip"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func folderSetup(t *testing.T, nodes []megatest.Node) (*fakeCloud, *WebDownloadProvider, *megatest.Folder, mega.Link) {
	t.Helper()
	m := megatest.Serve(t, "FakeF0ld", nodes)
	link := mega.Link{FolderID: "FakeF0ld", Key: m.Key}
	cloud := &fakeCloud{folders: map[string]cloudFolder{}, files: map[string]cloudFile{}, names: map[string]string{}, held: map[string]string{}}
	for _, n := range nodes {
		cloud.names[link.FileLink(n.Handle)] = n.Name
	}
	srv := httptest.NewServer(cloud)
	t.Cleanup(srv.Close)
	_, _, wp := NewProviders("pm", "key", WithBaseURL(srv.URL), WithMegaURL(m.URL))
	return cloud, wp, m, link
}

func folderLink(l mega.Link) string { return "https://mega.nz/folder/" + l.FolderID + "#" + l.Key }

func importTestFolder(t *testing.T, wp *WebDownloadProvider, l mega.Link) (debrid.ProviderDownloadID, group) {
	t.Helper()
	id, err := wp.AddLink(context.Background(), folderLink(l), debrid.AddOptions{})
	if err != nil {
		t.Fatalf("AddLink() error = %v", err)
	}
	g, ok := parseGroup(id)
	if !ok {
		t.Fatalf("AddLink() = %q, not a folder import", id)
	}
	return id, g
}

// transferFor is the transfer a file was imported as.
func transferFor(t *testing.T, cloud *fakeCloud, l mega.Link, handle string) string {
	t.Helper()
	for _, c := range cloud.creates {
		if c.Get("src") == l.FileLink(handle) {
			if tr := cloud.transfer(cloud.held[c.Get("src")]); tr != nil {
				return tr.id
			}
			for _, tr := range cloud.transfers {
				if tr.name == cloud.names[l.FileLink(handle)] {
					return tr.id
				}
			}
		}
	}
	t.Fatalf("no transfer for %s", handle)
	return ""
}

func finishAll(t *testing.T, cloud *fakeCloud, l mega.Link) {
	t.Helper()
	for _, n := range megaTree {
		if !n.Folder {
			cloud.finish(transferFor(t, cloud, l, n.Handle), n.Size)
		}
	}
}

func TestImportFolder_RebuildsTheTree(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, g := importTestFolder(t, wp, l)

	root := cloud.folders[g.root]
	if root.name != "test" || root.parent != "" {
		t.Errorf("root folder = %+v, want test at the top", root)
	}
	var sub string
	for fid, f := range cloud.folders {
		if f.name == "sub folder" && f.parent == g.root {
			sub = fid
		}
	}
	if len(cloud.folders) != 2 || sub == "" {
		t.Fatalf("folders = %+v, want test and test/sub folder", cloud.folders)
	}
	want := map[string]string{"IsoF1le0": g.root, "CdF1le00": g.root, "TxtF1le0": sub}
	if len(cloud.creates) != len(want) {
		t.Fatalf("transfer/create called %d times, want %d", len(cloud.creates), len(want))
	}
	for _, c := range cloud.creates {
		handle := c.Get("src")[strings.LastIndex(c.Get("src"), "/")+1:]
		if c.Get("src") != l.FileLink(handle) || c.Get("folder_id") != want[handle] {
			t.Errorf("transfer/create %v, want %s into %s", c, l.FileLink(handle), want[handle])
		}
	}
	if got := wp.Members(id); len(got) != 3 || len(g.members) != 3 || g.members[0].folder != "" {
		t.Errorf("Members() = %v, group = %+v", got, g)
	}
	if wp.Members("t1") != nil {
		t.Error("Members() of an ordinary transfer, want none")
	}
}

func TestFolderStatus_SumsItsTransfers(t *testing.T) {
	ctx := context.Background()
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, _ := importTestFolder(t, wp, l)
	status := func() debrid.DownloadStatus {
		t.Helper()
		wp.c.forgetListing()
		st, err := wp.Status(ctx, id)
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		return st
	}

	half := 0.5
	cloud.transfers[0].progress = &half
	cloud.transfers[1].status = "queued"
	st := status()
	if st.Name != "test" || st.State != debrid.StateDownloading || st.Progress != 0.5/3 || st.ID != id {
		t.Errorf("running = %+v", st)
	}

	cloud.finish(transferFor(t, cloud, l, "IsoF1le0"), 311682)
	if after := status(); after.Activity == st.Activity {
		t.Errorf("activity %q did not change when a file finished", after.Activity)
	}

	finishAll(t, cloud, l)
	if st := status(); st.State != debrid.StateCompleted || st.Progress != 1 || st.SizeBytes != 311682+18995 {
		t.Errorf("finished = %+v", st)
	}

	failed := transferFor(t, cloud, l, "CdF1le00")
	cloud.transfer(failed).status, cloud.transfer(failed).message = "error", "Link is dead"
	if st := status(); st.State != debrid.StateError || st.RawState != "wired-cd.torrent: Link is dead" {
		t.Errorf("failed = %+v", st)
	}

	cloud.transfers = cloud.transfers[1:]
	if st := status(); st.State != debrid.StateError || !strings.Contains(st.RawState, "1 of the folder's 3 files are no longer") {
		t.Errorf("missing = %+v", st)
	}
}

func filePaths(t *testing.T, wp *WebDownloadProvider, id debrid.ProviderDownloadID) ([]string, error) {
	t.Helper()
	wp.c.forgetListing()
	files, err := wp.Files(context.Background(), id)
	var out []string
	for _, f := range files {
		out = append(out, fmt.Sprintf("%s %d", f.Path, f.SizeBytes))
	}
	sort.Strings(out)
	return out, err
}

func TestFolderFiles_KeepTheLayout(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, _ := importTestFolder(t, wp, l)
	finishAll(t, cloud, l)
	got, err := filePaths(t, wp, id)
	want := []string{"sub folder/sub folder test.txt 0", "ubuntu.torrent 311682", "wired-cd.torrent 18995"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Files() = %q, %v; want %q", got, err, want)
	}
}

// Importing a folder whose files the account still holds hands back the
// existing transfers, whose files stay where they were. They are moved in.
func TestFolderFiles_MoveAHeldFileIntoPlace(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	cloud.folders["elsewhere"] = cloudFolder{name: "an earlier import"}
	cloud.transfers = append(cloud.transfers, &cloudTransfer{id: "old", name: "wired-cd.torrent", status: "running", folder: "elsewhere"})
	cloud.held[l.FileLink("CdF1le00")] = "old"

	id, g := importTestFolder(t, wp, l)
	if !slices.Contains(g.members, member{transfer: "old", folder: g.root}) {
		t.Fatalf("members = %+v, want the held transfer recorded with its folder", g.members)
	}
	finishAll(t, cloud, l)
	got, err := filePaths(t, wp, id)
	if err != nil || len(got) != 3 || len(cloud.pastes) != 1 || cloud.pastes[0].Get("id") != g.root {
		t.Errorf("Files() = %q, %v; pastes %v", got, err, cloud.pastes)
	}
}

// Fetching part of a folder and calling it done is the failure to avoid.
func TestFolderFiles_AShortFolderIsAnError(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, _ := importTestFolder(t, wp, l)
	finishAll(t, cloud, l)
	for fid, f := range cloud.files {
		if f.name == "wired-cd.torrent" {
			f.folder = "lost"
			cloud.files[fid] = f
		}
	}
	if _, err := filePaths(t, wp, id); err == nil || !strings.Contains(err.Error(), "2 of its 3 files") {
		t.Errorf("Files() error = %v, want the folder reported short", err)
	}
}

// Importing a Mega folder again while the first import is still on the
// account: Premiumize refuses a second folder of the same name, and hands back
// the transfers it already has, whose files then move to the new import.
func TestImportFolder_AgainWhileTheFirstIsThere(t *testing.T) {
	ctx := context.Background()
	cloud, wp, _, l := folderSetup(t, megaTree)
	first, _ := importTestFolder(t, wp, l)
	finishAll(t, cloud, l)

	second, g := importTestFolder(t, wp, l)
	if name := cloud.folders[g.root].name; name != "test (2)" {
		t.Errorf("second folder = %q, want test (2)", name)
	}
	for _, m := range g.members {
		if m.folder == "" {
			t.Errorf("member %+v not recorded as held", m)
		}
	}
	if st, err := wp.Status(ctx, second); err != nil || st.Name != "test" || st.State != debrid.StateCompleted {
		t.Errorf("Status() = %+v, %v; want it named as on Mega, and finished", st, err)
	}
	got, err := filePaths(t, wp, second)
	if err != nil || len(got) != 3 {
		t.Errorf("second import's files = %q, %v; want all three moved in", got, err)
	}
	if _, err := filePaths(t, wp, first); err == nil {
		t.Error("the first import still claims files it no longer holds")
	}
}

func TestImportFolder_UndoesAFailure(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	cloud.transfers = append(cloud.transfers, &cloudTransfer{id: "old", name: "ubuntu.torrent", status: "finished"})
	cloud.held[l.FileLink("IsoF1le0")] = "old"
	cloud.failSrc = l.FileLink("TxtF1le0")

	_, err := wp.AddLink(context.Background(), folderLink(l), debrid.AddOptions{})
	if err == nil || !strings.Contains(err.Error(), "sub folder/sub folder test.txt") {
		t.Fatalf("AddLink() error = %v, want one naming the file", err)
	}
	if len(cloud.folders) != 0 || len(cloud.transfers) != 1 || cloud.transfers[0].id != "old" {
		t.Errorf("left behind: folders %v, transfers %+v; want only the transfer that was already there", cloud.folders, cloud.transfers)
	}
}

func TestFolderDelete(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, g := importTestFolder(t, wp, l)
	finishAll(t, cloud, l)
	// A later import of the same folder took this file into its own folder.
	moved := transferFor(t, cloud, l, "CdF1le00")
	cloud.folders["later"] = cloudFolder{name: "test"}
	file := cloud.files[cloud.transfer(moved).fileID]
	file.folder = "later"
	cloud.files[cloud.transfer(moved).fileID] = file

	if err := wp.Delete(context.Background(), id, true); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if len(cloud.transfers) != 1 || cloud.transfers[0].id != moved || !slices.Contains(cloud.deleted, "folder "+g.root) {
		t.Errorf("after delete: transfers %+v, deleted %v; want all but the moved one gone, and the folder", cloud.transfers, cloud.deleted)
	}
}

func TestFolderZip(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, g := importTestFolder(t, wp, l)
	if _, err := wp.RequestZipDownloadLink(context.Background(), id); err != nil || len(cloud.zips) != 1 || cloud.zips[0].Get("folders[]") != g.root {
		t.Errorf("zip: err %v, calls %v", err, cloud.zips)
	}
}

func TestImportFolder_Limits(t *testing.T) {
	big := []megatest.Node{{Handle: "root", Parent: "owner", Folder: true, Name: "big"}}
	for i := range maxFolderFiles + 1 {
		big = append(big, megatest.Node{Handle: fmt.Sprintf("f%03d", i), Parent: "root", Name: fmt.Sprintf("%03d.mp3", i), Size: 1})
	}
	cloud, wp, _, l := folderSetup(t, big)
	if _, err := wp.AddLink(context.Background(), folderLink(l), debrid.AddOptions{}); err == nil || len(cloud.folders) != 0 {
		t.Errorf("too many files: err %v, folders %v", err, cloud.folders)
	}

	empty := []megatest.Node{{Handle: "root", Parent: "owner", Folder: true, Name: "empty"}}
	cloud, wp, _, l = folderSetup(t, empty)
	if _, err := wp.AddLink(context.Background(), folderLink(l), debrid.AddOptions{}); err == nil || len(cloud.folders) != 0 {
		t.Errorf("empty folder: err %v, folders %v", err, cloud.folders)
	}
}

// The older link form can name one file inside the folder.
func TestImportFolder_LinkToOneFile(t *testing.T) {
	cloud, wp, _, l := folderSetup(t, megaTree)
	id, err := wp.AddLink(context.Background(), "https://mega.nz/#F!FakeF0ld!"+l.Key+"!CdF1le00", debrid.AddOptions{})
	if _, isGroup := parseGroup(id); err != nil || isGroup || len(cloud.creates) != 1 || cloud.creates[0].Get("src") != l.FileLink("CdF1le00") {
		t.Errorf("id %q, err %v, creates %v", id, err, cloud.creates)
	}
}
