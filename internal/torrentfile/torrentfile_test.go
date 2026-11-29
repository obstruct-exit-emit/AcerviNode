package torrentfile_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/acervinode/acervinode/internal/torrentfile"
)

// The infohash itself is covered through internal/qbittorrent's tests, which
// predate this package and still pass through its one-line wrapper.

func bstr(s string) string { return strconv.Itoa(len(s)) + ":" + s }

// torrent builds a .torrent whose info dictionary holds infoEntries, already
// bencoded, between a length and the pieces.
func torrent(infoEntries string) []byte {
	return []byte("d" + bstr("announce") + bstr("http://tracker.invalid/announce") +
		bstr("info") + "d" + bstr("length") + "i1e" + infoEntries +
		bstr("piece length") + "i16384e" + bstr("pieces") + bstr(strings.Repeat("\x00", 20)) + "ee")
}

func named(name string) []byte { return torrent(bstr("name") + bstr(name)) }

func TestName_ReadsTheInfoDictionarysName(t *testing.T) {
	for _, name := range []string{"Laserguns", "Some.Show.S01E01.1080p.WEB.h264-GRP", "name with spaces", "日本語のタイトル", "...", strings.Repeat("a", 255)} {
		if got := torrentfile.Name(named(name)); got != name {
			t.Errorf("Name() = %q, want %q", got, name)
		}
	}
}

// libtorrent prefers "name.utf-8" where a torrent carries both; so does this.
func TestName_PrefersTheUTF8Key(t *testing.T) {
	data := torrent(bstr("name") + bstr("Caf\xe9") + bstr("name.utf-8") + bstr("Café"))
	if got := torrentfile.Name(data); got != "Café" {
		t.Errorf("Name() = %q, want the name.utf-8 value", got)
	}
}

// A folder on disk is made from the name, so anything that is not one plain
// path element is refused rather than cleaned up into a guess.
func TestName_RefusesWhatIsNotOnePlainPathElement(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../escape", "a/b", `a\b`, "/abs", "nul\x00byte", "tab\tin it", "bad \xff utf-8", strings.Repeat("a", 256)} {
		if got := torrentfile.Name(named(name)); got != "" {
			t.Errorf("Name() of a torrent named %q = %q, want empty", name, got)
		}
	}
	// An unsafe name.utf-8 is not rescued by a safe "name".
	data := torrent(bstr("name") + bstr("fine") + bstr("name.utf-8") + bstr("../escape"))
	if got := torrentfile.Name(data); got != "" {
		t.Errorf("Name() with an unsafe name.utf-8 = %q, want empty", got)
	}
}

// Only the top-level info dictionary's own name counts.
func TestName_OnlyTheInfoDictionarysOwnName(t *testing.T) {
	outside := []byte("d" + bstr("info") + "d" + bstr("length") + "i1e" + "e" + bstr("name") + bstr("Outside") + "e")
	if got := torrentfile.Name(outside); got != "" {
		t.Errorf("Name() with a name outside info = %q, want empty", got)
	}
	nested := []byte("d" + bstr("comment") + "d" + bstr("info") + "d" + bstr("name") + bstr("Nested") + "ee" +
		bstr("info") + "d" + bstr("name") + bstr("Real") + "ee")
	if got := torrentfile.Name(nested); got != "Real" {
		t.Errorf("Name() with a nested info key = %q, want the top-level info's name", got)
	}
	if got := torrentfile.Name(torrent(bstr("name") + "i7e")); got != "" {
		t.Errorf("Name() with a name that is not a string = %q, want empty", got)
	}
	if got := torrentfile.Name(torrent(bstr("name") + bstr("Fine") + bstr("name.utf-8") + "i7e")); got != "Fine" {
		t.Errorf("Name() with a name.utf-8 that is not a string = %q, want the plain name", got)
	}
}

func TestName_RefusesWhatIsNotATorrent(t *testing.T) {
	for _, in := range []string{"", "hello world", "d4:infoi1ee", "d4:infod4:name", "l4:infoe", "fake torrent bytes"} {
		if got := torrentfile.Name([]byte(in)); got != "" {
			t.Errorf("Name(%q) = %q, want empty", in, got)
		}
	}
}
