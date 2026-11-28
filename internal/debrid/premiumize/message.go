package premiumize

import (
	"regexp"
	"strconv"
	"strings"
)

// A running transfer reports almost everything in its free-text message.
// Observed, torrent:
//
//	4.59 MB/s from 0 peer, 10.5 MB of 421.7 MB,  1 min left
//	0.00 KB/s from 34 peers, 421.5 MB of 421.7 MB, unknown left
//
// NZB, which mostly sits at 0% until near the end:
//
//	42% of 1086.06 MB. ETA is 0:00:08
//
// and, for both, once downloaded:
//
//	Queued...
//	Moving to cloud
//	Uploading file 1 of 2: ( 0 B of 953.67 MB total)
//	File 1 of  2: 174.75 MB of 953.67 MB uploaded
//
// Units are binary: a 1,000,000,000 byte file reads as 953.67 MB.
type transferMessage struct {
	speed  int64 // bytes per second
	peers  int64
	size   int64 // the whole download; 0 if the message does not say
	eta    int64 // seconds
	stored bool  // downloaded, and being moved into cloud storage
}

const amount = `([\d.]+) ?(Bytes|B|KB|MB|GB|TB)`

var (
	torrentMessage = regexp.MustCompile(`^\s*` + amount + `/s from (\d+) peers?, [^,]*? of ` + amount + `,(.*)$`)
	nzbMessage     = regexp.MustCompile(`^\s*\d+% of ` + amount + `\. ETA is (\d+):(\d\d):(\d\d)`)
	storingMessage = regexp.MustCompile(`^\s*(Moving to cloud|Uploading file \d|File\s+\d+ of\s+\d+:)`)
	// "unit" is matched by its start: sec/second(s), min(s), hour(s), day(s).
	// Only seconds and min have been seen.
	timeLeft = regexp.MustCompile(`(\d+)\s*(sec|min|hour|day)[a-z]*`)
)

func parseBytes(number, unit string) int64 {
	v, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0
	}
	scale := map[string]float64{"Bytes": 1, "B": 1, "KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40}[unit]
	return int64(v * scale)
}

func parseCount(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func parseMessage(msg string) transferMessage {
	if m := torrentMessage.FindStringSubmatch(msg); m != nil {
		out := transferMessage{speed: parseBytes(m[1], m[2]), peers: parseCount(m[3]), size: parseBytes(m[4], m[5])}
		if left, ok := strings.CutSuffix(strings.TrimSpace(m[6]), "left"); ok {
			seconds := map[string]int64{"sec": 1, "min": 60, "hour": 3600, "day": 86400}
			for _, part := range timeLeft.FindAllStringSubmatch(left, -1) {
				out.eta += parseCount(part[1]) * seconds[part[2]]
			}
		}
		return out
	}
	if m := nzbMessage.FindStringSubmatch(msg); m != nil {
		return transferMessage{size: parseBytes(m[1], m[2]), eta: parseCount(m[3])*3600 + parseCount(m[4])*60 + parseCount(m[5])}
	}
	return transferMessage{stored: storingMessage.MatchString(msg)}
}
