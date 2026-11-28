package premiumize

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/acervinode/acervinode/internal/debrid"
)

// Variables, not constants: Go refuses to convert a fractional constant to an
// integer.
var (
	mib = float64(1 << 20)
	kib = float64(1 << 10)
)

// Every message below was recorded from the live API.
func TestParseMessage(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want transferMessage
	}{
		{"0.00 KB/s from 0 peer, 0 Bytes of 421.7 MB, unknown left", transferMessage{size: int64(421.7 * mib)}},
		{"4.59 MB/s from 0 peer, 10.5 MB of 421.7 MB,  1 min left", transferMessage{speed: int64(4.59 * mib), size: int64(421.7 * mib), eta: 60}},
		{"30.34 MB/s from 20 peers, 155.3 MB of 421.7 MB,  8 seconds left", transferMessage{speed: int64(30.34 * mib), peers: 20, size: int64(421.7 * mib), eta: 8}},
		{"512.00 KB/s from 29 peers, 412.7 MB of 421.7 MB, 18 seconds left", transferMessage{speed: int64(512 * kib), peers: 29, size: int64(421.7 * mib), eta: 18}},
		{"840.00 KB/s from 33 peers, 421.5 MB of 421.7 MB,  0 second left", transferMessage{speed: int64(840 * kib), peers: 33, size: int64(421.7 * mib)}},
		{"0% of 1086.06 MB. ETA is 0:06:57", transferMessage{size: int64(1086.06 * mib), eta: 417}},
		{"78% of 1086.06 MB. ETA is 0:00:03", transferMessage{size: int64(1086.06 * mib), eta: 3}},
		{"Queued...", transferMessage{}},
		{"Moving to cloud", transferMessage{stored: true}},
		{"Uploading file 1 of 2: ( 0 B of 953.67 MB total)", transferMessage{stored: true}},
		{"File 1 of  2: 174.75 MB of 953.67 MB uploaded ", transferMessage{stored: true}},
		{"File 1 of  1: 0 B of 421.72 MB uploaded ", transferMessage{stored: true}},
		{"Loading...", transferMessage{}},
		{"Grabbing...", transferMessage{}},
		{"Downloading... 5% done.", transferMessage{}},
	} {
		if got := parseMessage(tc.msg); got != tc.want {
			t.Errorf("parseMessage(%q) = %+v, want %+v", tc.msg, got, tc.want)
		}
	}
}

// Activity must change while Premiumize is working though progress is not
// moving, and only then, or the stuck-download watchdog is blinded.
func TestActivity_ChangesOnlyWhenSomethingMoved(t *testing.T) {
	c := newClient("key")
	activity := func(msg string) string {
		st := debrid.DownloadStatus{State: debrid.StateDownloading}
		c.applyProgress(&st, "t", msg)
		return st.Activity
	}
	steps := []struct {
		msg   string
		moved bool
	}{
		{"0% of 1086.06 MB. ETA is 0:06:57", false}, // first sighting
		{"0% of 1086.06 MB. ETA is 0:06:57", false},
		{"0% of 1086.06 MB. ETA is 0:06:53", true},  // counting down
		{"0% of 1086.06 MB. ETA is 0:07:14", false}, // estimate got worse
		{"0% of 1086.06 MB. ETA is 0:07:08", true},
		{"File 1 of  2: 0 B of 953.67 MB uploaded ", true},
		{"File 1 of  2: 0 B of 953.67 MB uploaded ", false},
		{"File 1 of  2: 174.75 MB of 953.67 MB uploaded ", true},
	}
	last := ""
	for i, s := range steps {
		got := activity(s.msg)
		if i > 0 && (got != last) != s.moved {
			t.Errorf("step %d %q: activity changed = %v, want %v", i, s.msg, got != last, s.moved)
		}
		last = got
	}
}

// A running transfer's whole life: the size and time left are shown while
// downloading, and the upload to cloud storage that follows, which restarts
// Premiumize's own progress from 0, does not send ours backwards.
func TestStatus_FollowsATransferThroughItsStages(t *testing.T) {
	var step atomic.Value
	step.Store([2]string{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/job/src" {
			w.Header().Set("Content-Disposition", `attachment; filename="a.nzb"`)
			return
		}
		s := step.Load().([2]string)
		io.WriteString(w, fmt.Sprintf(`{"status":"success","transfers":[{"id":"t","name":"a.nzb","status":"running","progress":%s,"message":%q}]}`, s[0], s[1]))
	}))
	t.Cleanup(srv.Close)
	_, up, _ := NewProviders("pm", "key", WithBaseURL(srv.URL))

	at := func(progress, msg string) debrid.DownloadStatus {
		t.Helper()
		step.Store([2]string{progress, msg})
		list, err := up.List(context.Background())
		if err != nil || len(list) != 1 {
			t.Fatalf("List() = %v, %v", list, err)
		}
		return list[0]
	}
	size := int64(1086.06 * mib)

	down := at("0.42", "42% of 1086.06 MB. ETA is 0:00:08")
	if down.Progress != 0.42 || down.SizeBytes != size || down.ETASeconds != 8 || down.Phase != "" {
		t.Errorf("downloading = %+v", down)
	}
	for _, s := range [][2]string{
		{"1", "Queued..."},
		{"1", "Moving to cloud"},
		{"0", "Uploading file 1 of 2: ( 0 B of 953.67 MB total)"},
		{"0.18", "File 1 of  2: 174.75 MB of 953.67 MB uploaded "},
	} {
		got := at(s[0], s[1])
		if got.Progress != storingProgress || got.SizeBytes != size || got.Phase != "processing" || got.ETASeconds != 0 || got.State != debrid.StateDownloading {
			t.Errorf("%q = progress %v size %d phase %q eta %d state %s, want it held at %v with the size kept", s[1], got.Progress, got.SizeBytes, got.Phase, got.ETASeconds, got.State, storingProgress)
		}
	}
}
