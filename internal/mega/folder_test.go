package mega_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/acervinode/acervinode/internal/mega"
	"github.com/acervinode/acervinode/internal/mega/megatest"
)

func TestParseFolderLink(t *testing.T) {
	for _, tc := range []struct {
		link string
		want mega.Link
		ok   bool
	}{
		{"https://mega.nz/folder/FakeF0ld#fakeFolderKeyForTests_", mega.Link{FolderID: "FakeF0ld", Key: "fakeFolderKeyForTests_"}, true},
		{"  https://www.mega.nz/folder/FakeF0ld#fake-KEY/  ", mega.Link{FolderID: "FakeF0ld", Key: "fake-KEY"}, true},
		{"https://mega.nz/folder/FakeF0ld#key/folder/SubF0ldr", mega.Link{FolderID: "FakeF0ld", Key: "key", Node: "SubF0ldr"}, true},
		{"https://mega.co.nz/#F!FakeF0ld!key", mega.Link{FolderID: "FakeF0ld", Key: "key"}, true},
		{"https://mega.nz/#F!FakeF0ld!key!TxtF1le0", mega.Link{FolderID: "FakeF0ld", Key: "key", Node: "TxtF1le0"}, true},
		// One file of a folder, or a file shared on its own, is not a folder.
		{"https://mega.nz/folder/FakeF0ld#key/file/TxtF1le0", mega.Link{}, false},
		{"https://mega.nz/file/TxtF1le0#key", mega.Link{}, false},
		{"https://mega.nz/folder/FakeF0ld", mega.Link{}, false},
		{"https://example.com/folder/FakeF0ld#key", mega.Link{}, false},
	} {
		got, ok := mega.ParseFolderLink(tc.link)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseFolderLink(%q) = %+v, %v; want %+v, %v", tc.link, got, ok, tc.want, tc.ok)
		}
	}
}

// Shaped like the folder used to test this live, with made-up handles: files
// at the top level, and an empty one in a subfolder.
var testTree = []megatest.Node{
	{Handle: "RootN0de", Parent: "owner", Folder: true, Name: "test"},
	{Handle: "SubF0ldr", Parent: "RootN0de", Folder: true, Name: "sub folder"},
	{Handle: "TxtF1le0", Parent: "SubF0ldr", Name: "sub folder test.txt", Size: 0},
	{Handle: "IsoF1le0", Parent: "RootN0de", Name: "ubuntu-24.04.5-live-server-amd64.iso.torrent", Size: 311682},
	{Handle: "CdF1le00", Parent: "RootN0de", Name: "wired-cd.torrent", Size: 18995},
}

func list(t *testing.T, f *megatest.Folder, l mega.Link) (mega.Tree, error) {
	t.Helper()
	return mega.List(context.Background(), http.DefaultClient, f.URL, l)
}

func paths(t *testing.T, tree mega.Tree, nodes []mega.Node) []string {
	t.Helper()
	var out []string
	for _, n := range nodes {
		p, ok := tree.Path(n.Handle)
		if !ok {
			t.Fatalf("Path(%s) not below the root", n.Handle)
		}
		out = append(out, p)
	}
	return out
}

func TestList_ReadsTheTree(t *testing.T) {
	f := megatest.Serve(t, "FakeF0ld", testTree)
	tree, err := list(t, f, mega.Link{FolderID: "FakeF0ld", Key: f.Key})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if tree.Root.Name != "test" || !tree.Root.Folder {
		t.Errorf("root = %+v, want the folder named test", tree.Root)
	}
	want := []string{"ubuntu-24.04.5-live-server-amd64.iso.torrent", "wired-cd.torrent", "sub folder/sub folder test.txt"}
	if got := paths(t, tree, tree.Files()); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("files = %q, want %q", got, want)
	}
	if got := paths(t, tree, tree.Folders()); len(got) != 1 || got[0] != "sub folder" {
		t.Errorf("folders = %q, want [sub folder]", got)
	}
	if files := tree.Files(); files[0].Size != 311682 || files[0].Parent != "RootN0de" {
		t.Errorf("first file = %+v", files[0])
	}
}

// Only the folder's public id goes to Mega; the key decrypts locally.
func TestList_NeverSendsTheKey(t *testing.T) {
	f := megatest.Serve(t, "FakeF0ld", testTree)
	if _, err := list(t, f, mega.Link{FolderID: "FakeF0ld", Key: f.Key}); err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(f.Requests) != 1 || strings.Contains(f.Requests[0], f.Key) {
		t.Errorf("requests = %q, want one, without the key", f.Requests)
	}
}

func TestList_LinkToASubfolder(t *testing.T) {
	f := megatest.Serve(t, "FakeF0ld", testTree)
	tree, err := list(t, f, mega.Link{FolderID: "FakeF0ld", Key: f.Key, Node: "SubF0ldr"})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if got := paths(t, tree, tree.Files()); tree.Root.Name != "sub folder" || len(got) != 1 || got[0] != "sub folder test.txt" {
		t.Errorf("root %q, files %q", tree.Root.Name, got)
	}
}

// The older link form can name a single file; the tree's root is then that file.
func TestList_LinkToAFile(t *testing.T) {
	f := megatest.Serve(t, "FakeF0ld", testTree)
	tree, err := list(t, f, mega.Link{FolderID: "FakeF0ld", Key: f.Key, Node: "CdF1le00"})
	if err != nil || tree.Root.Folder || tree.Root.Name != "wired-cd.torrent" {
		t.Errorf("root = %+v, err = %v", tree.Root, err)
	}
}

func TestList_Errors(t *testing.T) {
	f := megatest.Serve(t, "FakeF0ld", testTree)
	wrongKey := "AAAAAAAAAAAAAAAAAAAAAA"
	for _, tc := range []struct {
		name string
		link mega.Link
		want string
	}{
		{"wrong key", mega.Link{FolderID: "FakeF0ld", Key: wrongKey}, "could not read"},
		{"key not a key", mega.Link{FolderID: "FakeF0ld", Key: "short"}, "not valid"},
		{"no such folder", mega.Link{FolderID: "nope", Key: f.Key}, "does not exist"},
		{"no such node", mega.Link{FolderID: "FakeF0ld", Key: f.Key, Node: "nope"}, "not in the folder"},
	} {
		if _, err := list(t, f, tc.link); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one mentioning %q", tc.name, err, tc.want)
		}
	}
}
