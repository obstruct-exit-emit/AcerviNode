package qbittorrent

import "github.com/acervinode/acervinode/internal/torrentfile"

// Reading a .torrent's infohash out of the file itself.
//
// Sonarr and Radarr compute this the same way and use it as the DownloadId they
// track a grab by, so it is what we have to key on too. Without it a
// file-upload add had no hash at all until a poll backfilled one from the
// provider, and — more importantly — a lost add reply could only ever be
// reconciled by name, which is the best-effort half of the "a pending *arr add
// is claimed exactly once" invariant.
//
// How it is read, and why it never guesses, is in internal/torrentfile.

// infohashFromTorrentFile returns the lowercase hex v1 infohash of a .torrent
// file's contents, or "" if data is not a torrent this can read with certainty.
func infohashFromTorrentFile(data []byte) string {
	return torrentfile.InfoHash(data)
}
