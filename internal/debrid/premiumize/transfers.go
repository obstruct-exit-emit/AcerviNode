package premiumize

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acervinode/acervinode/internal/debrid"
)

// Premiumize keeps torrents, NZBs and plain links in one transfer list, and the
// list does not say which is which. It also carries no infohash and no size.
// Both are recovered here and cached:
//
//   - kind and infohash from /job/src, which never changes for a transfer;
//   - size from the finished transfer's folder or file.
type sourceKind int

const (
	kindTorrent sourceKind = iota + 1
	kindUsenet
	kindWeb
)

type source struct {
	kind sourceKind
	hash string // torrents only
	name string // the magnet's dn, if it had one
}

// transfer is one entry of /transfer/list. progress and message are null on a
// finished transfer, despite the documentation saying progress is 1.0.
type transfer struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Progress *float64 `json:"progress"`
	Message  *string  `json:"message"`
	FolderID *string  `json:"folder_id"`
	FileID   *string  `json:"file_id"`
}

func (t transfer) complete() bool { return t.Status == "finished" || t.Status == "seeding" }

// listTTL lets one poll pass's per-download Status calls share a listing, as
// there is no single-transfer endpoint.
const listTTL = 2 * time.Second

type cache struct {
	mu        sync.Mutex
	transfers []transfer
	fetchedAt time.Time
	sources   map[string]source
	sizes     map[string]int64 // keyed by folder or file id
	running   map[string]int64 // size last seen in a message, keyed by transfer id
	eta       map[string]etaSeen
	names     map[string]string // cloud folder names, by id
	uploads   map[string]string // an uploaded .torrent's own name, by transfer id, until it finishes
}

// rememberUpload keeps an uploaded .torrent's own name for its transfer; see
// status. Nothing is kept for a file that could not be read as a torrent.
func (c *client) rememberUpload(id, name string) {
	if name == "" {
		return
	}
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	if c.cache.uploads == nil {
		c.cache.uploads = map[string]string{}
	}
	c.cache.uploads[id] = name
}

// uploadName returns it, and forgets it once the transfer has finished: by
// then Premiumize uses the torrent's name as well.
func (c *client) uploadName(t transfer) string {
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	name := c.cache.uploads[t.ID]
	if t.complete() {
		delete(c.cache.uploads, t.ID)
	}
	return name
}

func (c *client) forgetListing() {
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	c.cache.fetchedAt = time.Time{}
}

func (c *client) fetchTransfers(ctx context.Context) ([]transfer, error) {
	var out struct {
		Transfers []transfer `json:"transfers"`
	}
	if err := c.get(ctx, "/transfer/list", nil, &out); err != nil {
		return nil, err
	}
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	c.cache.transfers, c.cache.fetchedAt = out.Transfers, time.Now()
	return out.Transfers, nil
}

func (c *client) findTransfer(ctx context.Context, id debrid.ProviderDownloadID) (transfer, error) {
	c.cache.mu.Lock()
	list, fresh := c.cache.transfers, time.Since(c.cache.fetchedAt) < listTTL
	c.cache.mu.Unlock()
	if fresh {
		for _, t := range list {
			if t.ID == string(id) {
				return t, nil
			}
		}
	}
	list, err := c.fetchTransfers(ctx)
	if err != nil {
		return transfer{}, err
	}
	for _, t := range list {
		if t.ID == string(id) {
			return t, nil
		}
	}
	return transfer{}, fmt.Errorf("premiumize: transfer %s not found", id)
}

func (c *client) sourceOf(ctx context.Context, id string) (source, error) {
	c.cache.mu.Lock()
	s, ok := c.cache.sources[id]
	c.cache.mu.Unlock()
	if ok {
		return s, nil
	}
	location, filename, err := c.jobSource(ctx, id)
	if err != nil {
		return source{}, err
	}
	s = classifySource(location, filename)
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	if c.cache.sources == nil {
		c.cache.sources = map[string]source{}
	}
	c.cache.sources[id] = s
	return s, nil
}

var hexHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// classifySource reads /job/src's answer. Observed: a magnet add redirects to
// the magnet; an uploaded torrent is "<infohash>.torrent?<signature>"; an
// uploaded NZB is "<hash>.nzb?<signature>"; a plain link redirects to itself.
func classifySource(location, filename string) source {
	if strings.HasPrefix(location, "magnet:") {
		s := source{kind: kindTorrent}
		if u, err := url.Parse(location); err == nil {
			q := u.Query()
			s.hash = normalizeHash(strings.TrimPrefix(q.Get("xt"), "urn:btih:"))
			s.name = q.Get("dn")
		}
		return s
	}
	if location != "" {
		return source{kind: kindWeb}
	}
	base, _, _ := strings.Cut(filename, "?")
	base = strings.ToLower(base)
	switch {
	case strings.HasSuffix(base, ".torrent"):
		return source{kind: kindTorrent, hash: normalizeHash(strings.TrimSuffix(base, ".torrent"))}
	case strings.HasSuffix(base, ".nzb"):
		return source{kind: kindUsenet}
	}
	return source{kind: kindWeb}
}

// normalizeHash returns a 40-hex infohash, converting the base32 form, or "".
func normalizeHash(h string) string {
	if len(h) == 32 {
		if raw, err := base32.StdEncoding.DecodeString(strings.ToUpper(h)); err == nil {
			return hex.EncodeToString(raw)
		}
	}
	h = strings.ToLower(h)
	if hexHash.MatchString(h) {
		return h
	}
	return ""
}

// list returns this kind's transfers.
func (c *client) list(ctx context.Context, kind sourceKind) ([]debrid.DownloadStatus, error) {
	transfers, err := c.fetchTransfers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]debrid.DownloadStatus, 0, len(transfers))
	for _, t := range transfers {
		src, err := c.sourceOf(ctx, t.ID)
		if err != nil {
			// A definite answer about one transfer must not freeze the whole
			// account. A transport failure or a rate limit fails the listing,
			// because leaving items out reads as their having vanished.
			var apiErr *APIError
			if errors.As(err, &apiErr) && !errors.Is(err, debrid.ErrRateLimited) {
				slog.Warn("premiumize: cannot tell what a transfer is, skipping it", "id", t.ID, "error", err)
				continue
			}
			return nil, err
		}
		if src.kind != kind {
			continue
		}
		st, err := c.status(ctx, t, src)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (c *client) statusByID(ctx context.Context, id debrid.ProviderDownloadID) (debrid.DownloadStatus, error) {
	if g, ok := parseGroup(id); ok {
		return c.groupStatus(ctx, g)
	}
	t, err := c.findTransfer(ctx, id)
	if err != nil {
		return debrid.DownloadStatus{}, err
	}
	src, err := c.sourceOf(ctx, t.ID)
	if err != nil {
		return debrid.DownloadStatus{}, err
	}
	return c.status(ctx, t, src)
}

// status converts one transfer. The only error it returns is a rate limit; a
// size that cannot be read is left at 0.
func (c *client) status(ctx context.Context, t transfer, src source) (debrid.DownloadStatus, error) {
	st := debrid.DownloadStatus{
		ID:       debrid.ProviderDownloadID(t.ID),
		Name:     t.Name,
		Hash:     src.hash,
		State:    mapStatus(t.Status),
		RawState: t.Status,
	}
	if t.Progress != nil {
		st.Progress = *t.Progress
	}
	switch src.kind {
	case kindTorrent:
		// A new transfer can report the placeholder "Foo" until its metadata
		// resolves. The first name stored becomes the folder name, so the
		// placeholder must not get through.
		if !t.complete() && t.Name == "Foo" {
			st.Name = src.name
		}
		if st.Name == "" {
			st.Name = src.name
		}
		// An uploaded .torrent Premiumize has to download is listed under the
		// uploaded file's name ("Laserguns_archive.torrent"), and switches
		// back and forth until it finishes. Its own name, read from the upload,
		// keeps that out of the folder name too.
		if name := c.uploadName(t); name != "" {
			st.Name = name
		}
		if src.hash != "" {
			st.OriginalURL = "magnet:?xt=urn:btih:" + src.hash
		}
	case kindUsenet:
		// An NZB is named by its file name, extension and all.
		if strings.HasSuffix(strings.ToLower(st.Name), ".nzb") {
			st.Name = st.Name[:len(st.Name)-len(".nzb")]
		}
	}
	msg := ""
	if t.Message != nil {
		msg = strings.TrimSpace(*t.Message)
	}
	if t.Status == "error" && msg != "" {
		st.RawState = msg
	}
	if st.State == debrid.StateDownloading {
		c.applyProgress(&st, t.ID, msg)
	}
	if t.complete() {
		st.Progress = 1
		size, err := c.sizeOf(ctx, t)
		if errors.Is(err, debrid.ErrRateLimited) {
			return debrid.DownloadStatus{}, err
		}
		if err != nil {
			slog.Debug("premiumize: could not read a transfer's size", "id", t.ID, "error", err)
		}
		st.SizeBytes = size
	}
	return st, nil
}

// mapStatus covers the documented values. running, finished and error were
// observed; queued and seeding were not.
func mapStatus(s string) debrid.DownloadState {
	switch s {
	case "queued":
		return debrid.StateQueued
	case "running":
		return debrid.StateDownloading
	case "finished", "seeding":
		return debrid.StateCompleted
	case "error":
		return debrid.StateError
	}
	return debrid.StateUnknown
}

// storingProgress is reported while a downloaded transfer is moved into cloud
// storage. Premiumize restarts its own progress from 0 for that upload. It
// stays short of 1, which the qBittorrent shim's clients read as finished.
const storingProgress = 0.999

// applyProgress fills in what a running transfer's message says.
func (c *client) applyProgress(st *debrid.DownloadStatus, id, msg string) {
	m := parseMessage(msg)
	// Peers stand in for seeders, which errs towards not calling a torrent
	// stalled.
	st.DownloadSpeedBytes, st.Seeders, st.ETASeconds = m.speed, m.peers, m.eta

	// The upload messages give one file's size, not the download's, so the
	// size last seen while downloading is kept.
	c.cache.mu.Lock()
	if m.size > 0 {
		if c.cache.running == nil {
			c.cache.running = map[string]int64{}
		}
		c.cache.running[id] = m.size
	}
	st.SizeBytes = c.cache.running[id]

	// What shows Premiumize is working while progress sits still. An NZB can
	// stay at 0% for most of its download with only the time left changing. It
	// counts when it falls: estimates wobble upwards as well, and one that
	// only grows is not progress.
	seen := c.cache.eta[id]
	if m.eta > 0 {
		if seen.last > 0 && m.eta < seen.last {
			seen.falls++
		}
		seen.last = m.eta
		if c.cache.eta == nil {
			c.cache.eta = map[string]etaSeen{}
		}
		c.cache.eta[id] = seen
	}
	c.cache.mu.Unlock()
	st.Activity = "eta fell " + strconv.Itoa(seen.falls)

	if m.stored || st.Progress >= 1 {
		st.Progress, st.Phase = storingProgress, "processing"
		// The upload's own byte count is the only thing left that changes.
		st.Activity = msg
	}
}

// etaSeen is the last time left a transfer reported, and how often it has
// fallen.
type etaSeen struct {
	last  int64
	falls int
}

type item struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
	Link     string `json:"link"`
	FolderID string `json:"folder_id"` // item/details only: the folder it is in
}

func (c *client) itemDetails(ctx context.Context, id string) (item, error) {
	var out item
	err := c.get(ctx, "/item/details", url.Values{"id": {id}}, &out)
	return out, err
}

// maxFolderDepth bounds the walk; no real release nests anywhere near it.
const maxFolderDepth = 20

func (c *client) walk(ctx context.Context, folderID, prefix string, depth int, out *[]debrid.DownloadFile) error {
	if depth > maxFolderDepth {
		return fmt.Errorf("premiumize: folders nested more than %d deep", maxFolderDepth)
	}
	var listing struct {
		Content []item `json:"content"`
	}
	if err := c.get(ctx, "/folder/list", url.Values{"id": {folderID}}, &listing); err != nil {
		return err
	}
	for _, e := range listing.Content {
		path := prefix + e.Name
		if e.Type == "folder" {
			if err := c.walk(ctx, e.ID, path+"/", depth+1, out); err != nil {
				return err
			}
			continue
		}
		*out = append(*out, debrid.DownloadFile{ProviderFileID: e.ID, Path: path, SizeBytes: e.Size})
	}
	return nil
}

// filesOf lists a finished transfer's files. A single-file download has a
// file_id and no folder_id.
func (c *client) filesOf(ctx context.Context, t transfer) ([]debrid.DownloadFile, error) {
	switch {
	case t.FileID != nil && *t.FileID != "":
		it, err := c.itemDetails(ctx, *t.FileID)
		if err != nil {
			return nil, err
		}
		return []debrid.DownloadFile{{ProviderFileID: *t.FileID, Path: it.Name, SizeBytes: it.Size}}, nil
	case t.FolderID != nil && *t.FolderID != "":
		var files []debrid.DownloadFile
		if err := c.walk(ctx, *t.FolderID, "", 0, &files); err != nil {
			return nil, err
		}
		return files, nil
	}
	return nil, nil
}

func (c *client) sizeOf(ctx context.Context, t transfer) (int64, error) {
	var key string
	switch {
	case t.FileID != nil && *t.FileID != "":
		key = "file:" + *t.FileID
	case t.FolderID != nil && *t.FolderID != "":
		key = "folder:" + *t.FolderID
	default:
		return 0, nil
	}
	c.cache.mu.Lock()
	size, ok := c.cache.sizes[key]
	c.cache.mu.Unlock()
	if ok {
		return size, nil
	}
	files, err := c.filesOf(ctx, t)
	if err != nil {
		return 0, err
	}
	for _, f := range files {
		size += f.SizeBytes
	}
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	if c.cache.sizes == nil {
		c.cache.sizes = map[string]int64{}
	}
	c.cache.sizes[key] = size
	return size, nil
}

func (c *client) files(ctx context.Context, id debrid.ProviderDownloadID) ([]debrid.DownloadFile, error) {
	if g, ok := parseGroup(id); ok {
		files, err := c.groupFiles(ctx, g)
		if err != nil {
			return nil, fmt.Errorf("premiumize: files: %w", err)
		}
		return files, nil
	}
	t, err := c.findTransfer(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("premiumize: files: %w", err)
	}
	if !t.complete() {
		return nil, nil
	}
	files, err := c.filesOf(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("premiumize: files: %w", err)
	}
	return files, nil
}

// link returns a file's CDN URL. It carries no API key.
func (c *client) link(ctx context.Context, fileID string) (string, error) {
	it, err := c.itemDetails(ctx, fileID)
	if err != nil {
		return "", fmt.Errorf("premiumize: download link: %w", err)
	}
	if it.Link == "" {
		return "", errors.New("premiumize: download link: none returned")
	}
	return it.Link, nil
}

func (c *client) zipLink(ctx context.Context, id debrid.ProviderDownloadID) (string, error) {
	form := url.Values{}
	g, isGroup := parseGroup(id)
	var t transfer
	if !isGroup {
		var err error
		if t, err = c.findTransfer(ctx, id); err != nil {
			return "", fmt.Errorf("premiumize: zip link: %w", err)
		}
	}
	switch {
	case isGroup:
		form.Set("folders[]", g.root)
	case t.FolderID != nil && *t.FolderID != "":
		form.Set("folders[]", *t.FolderID)
	case t.FileID != nil && *t.FileID != "":
		form.Set("files[]", *t.FileID)
	default:
		return "", errors.New("premiumize: zip link: the transfer has no files yet")
	}
	var out struct {
		Location string `json:"location"`
	}
	if err := c.post(ctx, "/zip/generate", form, &out); err != nil {
		return "", fmt.Errorf("premiumize: zip link: %w", err)
	}
	return out.Location, nil
}

// delete removes a transfer, and with it a finished transfer's folder or, for a
// single file, its file (both observed).
func (c *client) delete(ctx context.Context, id debrid.ProviderDownloadID) error {
	if g, ok := parseGroup(id); ok {
		return c.deleteGroup(ctx, g)
	}
	defer c.forgetListing()
	if err := c.post(ctx, "/transfer/delete", url.Values{"id": {string(id)}}, nil); err != nil {
		return fmt.Errorf("premiumize: delete: %w", err)
	}
	return nil
}

type created struct {
	ID      string   `json:"id"`
	Type    string   `json:"type"`
	Content []string `json:"content"` // the links inside a "container"
}

func (c *client) accepted(out created, err error) (debrid.ProviderDownloadID, error) {
	c.forgetListing()
	if err != nil {
		return "", fmt.Errorf("premiumize: add: %w", err)
	}
	if out.Type == "container" {
		if len(out.Content) == 0 {
			return "", errors.New("premiumize: add: this holds nothing that can be added")
		}
		return "", &debrid.ContainerError{Links: out.Content}
	}
	if out.ID == "" {
		return "", errors.New("premiumize: add: no transfer id in response")
	}
	return debrid.ProviderDownloadID(out.ID), nil
}

// createFromLink adds a magnet or link. Adding the same thing again returns the
// existing transfer's id.
//
// A folder link (observed with Mega, not only the .dlc/.ccf/.rsdf files the
// documentation mentions) creates nothing and answers with the links inside.
// A folder holding one is followed, once; one holding several comes back as a
// debrid.ContainerError.
func (c *client) createFromLink(ctx context.Context, src string) (debrid.ProviderDownloadID, error) {
	var out created
	err := c.post(ctx, "/transfer/create", url.Values{"src": {src}}, &out)
	if err == nil && out.Type == "container" && len(out.Content) == 1 {
		inner := out.Content[0]
		out = created{}
		err = c.post(ctx, "/transfer/create", url.Values{"src": {inner}}, &out)
	}
	return c.accepted(out, err)
}

// findNZB returns the listed usenet transfer made from exactly data, or "".
func (c *client) findNZB(ctx context.Context, data []byte) (debrid.ProviderDownloadID, error) {
	transfers, err := c.fetchTransfers(ctx)
	if err != nil {
		return "", err
	}
	for _, t := range transfers {
		src, err := c.sourceOf(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if src.kind != kindUsenet {
			continue
		}
		same, err := c.sourceIs(ctx, t.ID, data)
		if err != nil {
			return "", err
		}
		if same {
			return debrid.ProviderDownloadID(t.ID), nil
		}
	}
	return "", nil
}

func (c *client) createFromFile(ctx context.Context, filename string, data []byte) (debrid.ProviderDownloadID, error) {
	var out created
	err := c.upload(ctx, filename, data, &out)
	return c.accepted(out, err)
}
