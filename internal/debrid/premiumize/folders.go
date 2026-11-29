package premiumize

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/acervinode/acervinode/internal/debrid"
	"github.com/acervinode/acervinode/internal/mega"
)

// A Mega folder link is imported whole, as one download laid out exactly as on
// Mega.
//
// Premiumize takes a folder link only as a flat list of its files: its API, its
// published spec and its own website all work that way, the website adding
// each link on its own into whichever folder is selected. So the folder is
// rebuilt here, as JDownloader does it. Mega's listing gives the layout; a
// cloud folder is made for every folder in it, and each file is added into its
// own. Premiumize then holds the whole tree under one folder, which zips as
// one, and the importer fetches it to disk the same way.
//
// Premiumize records nothing that ties those transfers together, so the
// download's id carries it: "folder:<cloud folder id>:<transfer>,<transfer>,...".
// A transfer the account already held is written "<transfer>@<cloud folder>":
// adding a held link hands back the existing transfer, and its file stays where
// it was until groupFiles moves it into place.
const groupPrefix = "folder:"

// maxFolderFiles bounds one import. Each file is its own transfer/create call.
const maxFolderFiles = 100

type member struct {
	transfer string
	folder   string // where its file belongs, for a transfer already held
}

type group struct {
	root    string
	members []member
}

func (g group) id() debrid.ProviderDownloadID {
	parts := make([]string, len(g.members))
	for i, m := range g.members {
		parts[i] = m.transfer
		if m.folder != "" {
			parts[i] += "@" + m.folder
		}
	}
	return debrid.ProviderDownloadID(groupPrefix + g.root + ":" + strings.Join(parts, ","))
}

func parseGroup(id debrid.ProviderDownloadID) (group, bool) {
	rest, ok := strings.CutPrefix(string(id), groupPrefix)
	if !ok {
		return group{}, false
	}
	root, list, ok := strings.Cut(rest, ":")
	if !ok || root == "" || list == "" {
		return group{}, false
	}
	g := group{root: root}
	for part := range strings.SplitSeq(list, ",") {
		t, folder, _ := strings.Cut(part, "@")
		if t == "" {
			return group{}, false
		}
		g.members = append(g.members, member{transfer: t, folder: folder})
	}
	return g, true
}

// Members is debrid.GroupedDownloads: the transfers a folder import is made of.
func (p *WebDownloadProvider) Members(id debrid.ProviderDownloadID) []debrid.ProviderDownloadID {
	g, ok := parseGroup(id)
	if !ok {
		return nil
	}
	out := make([]debrid.ProviderDownloadID, len(g.members))
	for i, m := range g.members {
		out[i] = debrid.ProviderDownloadID(m.transfer)
	}
	return out
}

// importFolder rebuilds a Mega folder in the cloud and adds every file into its
// place. Nothing is left behind by a failure part way: the transfers it created
// and the folders are removed again.
func (c *client) importFolder(ctx context.Context, link mega.Link) (debrid.ProviderDownloadID, error) {
	listCtx, cancel := context.WithTimeout(ctx, c.timeout)
	tree, err := mega.List(listCtx, c.http, c.megaURL, link)
	cancel()
	if err != nil {
		return "", fmt.Errorf("premiumize: add folder: reading its layout from Mega: %w", err)
	}
	if !tree.Root.Folder {
		// The older link form named a single file inside the folder.
		return c.createFromLink(ctx, link.FileLink(tree.Root.Handle))
	}
	files := tree.Files()
	switch {
	case len(files) == 0:
		return "", errors.New("premiumize: add folder: the folder is empty")
	case len(files) > maxFolderFiles:
		return "", fmt.Errorf("premiumize: add folder: it holds %d files; %d is the most added at once", len(files), maxFolderFiles)
	}

	listed, err := c.fetchTransfers(ctx)
	if err != nil {
		return "", fmt.Errorf("premiumize: add folder: %w", err)
	}
	held := make(map[string]bool, len(listed))
	for _, t := range listed {
		held[t.ID] = true
	}

	root, err := c.createFolder(ctx, tree.Root.Name, "")
	if err != nil {
		return "", fmt.Errorf("premiumize: add folder: %w", err)
	}
	g := group{root: root}
	var fresh []string
	undo := func(cause error) (debrid.ProviderDownloadID, error) {
		// Even if the request that started this has gone away.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
		defer cancel()
		for _, id := range fresh {
			_ = c.post(cleanup, "/transfer/delete", url.Values{"id": {id}}, nil)
		}
		_ = c.post(cleanup, "/folder/delete", url.Values{"id": {root}}, nil)
		c.forgetListing()
		return "", cause
	}

	cloud := map[string]string{tree.Root.Handle: root}
	for _, f := range tree.Folders() {
		id, err := c.createFolder(ctx, f.Name, cloud[f.Parent])
		if err != nil {
			return undo(fmt.Errorf("premiumize: add folder: %w", err))
		}
		cloud[f.Handle] = id
	}
	for _, f := range files {
		folder := cloud[f.Parent]
		var out created
		err := c.post(ctx, "/transfer/create", url.Values{"src": {link.FileLink(f.Handle)}, "folder_id": {folder}}, &out)
		if err == nil && (out.ID == "" || out.Type == "container") {
			err = errors.New("premiumize did not take it as a file")
		}
		if err != nil {
			path, _ := tree.Path(f.Handle)
			return undo(fmt.Errorf("premiumize: add folder: %s: %w", path, err))
		}
		m := member{transfer: out.ID}
		if held[out.ID] {
			m.folder = folder
		} else {
			fresh = append(fresh, out.ID)
		}
		g.members = append(g.members, m)
	}
	c.forgetListing()
	c.rememberName(root, tree.Root.Name)
	return g.id(), nil
}

// maxNameTries bounds how many numbered names createFolder tries.
const maxNameTries = 50

// createFolder makes a cloud folder. Premiumize refuses a second folder of the
// same name in one place ("This folder already exists."), as when the same Mega
// folder is imported again, or when Mega holds two folders of one name side by
// side. A number is added then, as file managers do: "test (2)". Only the cloud
// folder is renamed; the download keeps Mega's name.
func (c *client) createFolder(ctx context.Context, name, parent string) (string, error) {
	try := name
	for n := 2; ; n++ {
		form := url.Values{"name": {try}}
		if parent != "" {
			form.Set("parent_id", parent)
		}
		var out struct {
			ID string `json:"id"`
		}
		err := c.post(ctx, "/folder/create", form, &out)
		if err == nil && out.ID == "" {
			err = errors.New("no id returned")
		}
		if err == nil {
			return out.ID, nil
		}
		if !folderExists(err) || n > maxNameTries {
			return "", fmt.Errorf("creating folder %q: %w", try, err)
		}
		try = fmt.Sprintf("%s (%d)", name, n)
	}
}

// folderExists matches on the message: the code is the same "transient_error"
// that unrelated failures use.
func folderExists(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && strings.Contains(strings.ToLower(apiErr.Message), "already exists")
}

func (c *client) rememberName(folder, name string) {
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	if c.cache.names == nil {
		c.cache.names = map[string]string{}
	}
	c.cache.names[folder] = name
}

// folderName is a cloud folder's name, best effort: it is only needed when the
// download is first recorded, when it is already known.
func (c *client) folderName(ctx context.Context, folder string) string {
	c.cache.mu.Lock()
	name, ok := c.cache.names[folder]
	c.cache.mu.Unlock()
	if ok {
		return name
	}
	var out struct {
		Name string `json:"name"`
	}
	if err := c.get(ctx, "/folder/list", url.Values{"id": {folder}}, &out); err != nil {
		return ""
	}
	c.rememberName(folder, out.Name)
	return out.Name
}

// currentTransfers is the listing, from the cache while it is fresh.
func (c *client) currentTransfers(ctx context.Context) (map[string]transfer, error) {
	c.cache.mu.Lock()
	list, fresh := c.cache.transfers, time.Since(c.cache.fetchedAt) < listTTL
	c.cache.mu.Unlock()
	if !fresh {
		var err error
		if list, err = c.fetchTransfers(ctx); err != nil {
			return nil, err
		}
	}
	out := make(map[string]transfer, len(list))
	for _, t := range list {
		out[t.ID] = t
	}
	return out, nil
}

// groupStatus is a folder import's status, summed over its transfers.
func (c *client) groupStatus(ctx context.Context, g group) (debrid.DownloadStatus, error) {
	transfers, err := c.currentTransfers(ctx)
	if err != nil {
		return debrid.DownloadStatus{}, err
	}
	st := debrid.DownloadStatus{ID: g.id(), Name: c.folderName(ctx, g.root)}
	var (
		done, queued, missing, unfinished, storing int
		weighted, progress                         float64
		sized                                      = true
		failed                                     string
		activity                                   []string
	)
	for _, m := range g.members {
		t, ok := transfers[m.transfer]
		if !ok {
			missing++
			continue
		}
		ms, err := c.status(ctx, t, source{kind: kindWeb})
		if err != nil {
			return debrid.DownloadStatus{}, err
		}
		st.SizeBytes += ms.SizeBytes
		sized = sized && ms.SizeBytes > 0
		weighted += ms.Progress * float64(ms.SizeBytes)
		progress += ms.Progress
		switch ms.State {
		case debrid.StateCompleted:
			done++
			continue
		case debrid.StateError:
			if failed == "" {
				failed = t.Name + ": " + ms.RawState
			}
		case debrid.StateQueued:
			queued++
		}
		unfinished++
		if ms.Phase == "processing" {
			storing++
		}
		st.DownloadSpeedBytes += ms.DownloadSpeedBytes
		st.ETASeconds = max(st.ETASeconds, ms.ETASeconds)
		activity = append(activity, ms.Activity)
	}

	n := len(g.members)
	st.RawState = fmt.Sprintf("%d of %d files done", done, n)
	switch {
	case missing > 0:
		st.State = debrid.StateError
		st.RawState = fmt.Sprintf("%d of the folder's %d files are no longer on the account", missing, n)
	case failed != "":
		st.State, st.RawState = debrid.StateError, failed
	case done == n:
		st.State, st.Progress = debrid.StateCompleted, 1
		return st, nil
	case done == 0 && queued == unfinished:
		st.State = debrid.StateQueued
	default:
		st.State = debrid.StateDownloading
	}
	if present := n - missing; sized && st.SizeBytes > 0 {
		st.Progress = weighted / float64(st.SizeBytes)
	} else if present > 0 {
		st.Progress = progress / float64(present)
	}
	if unfinished > 0 && storing == unfinished {
		st.Phase = "processing"
	}
	// Something finishing, or any transfer moving, is movement -- see
	// debrid.DownloadStatus.Activity.
	st.Activity = fmt.Sprintf("%d done; %s", done, strings.Join(activity, "|"))
	return st, nil
}

// groupFiles lists a folder import's files with their paths below its folder,
// so they reach disk laid out as on Mega.
//
// A file the account already held stays where it was when added again, so it
// is moved into place first. If the folder still lacks files once every
// transfer has finished, that is an error, never a short list: the importer
// would otherwise fetch part of the folder and call it done.
func (c *client) groupFiles(ctx context.Context, g group) ([]debrid.DownloadFile, error) {
	transfers, err := c.currentTransfers(ctx)
	if err != nil {
		return nil, err
	}
	finished := 0
	for _, m := range g.members {
		t, ok := transfers[m.transfer]
		if !ok || !t.complete() {
			continue
		}
		finished++
		if m.folder == "" || t.FileID == nil || *t.FileID == "" {
			continue
		}
		it, err := c.itemDetails(ctx, *t.FileID)
		if err != nil {
			return nil, err
		}
		if it.FolderID != m.folder {
			if err := c.post(ctx, "/folder/paste", url.Values{"id": {m.folder}, "files[]": {*t.FileID}}, nil); err != nil {
				return nil, fmt.Errorf("moving %q into the folder: %w", t.Name, err)
			}
		}
	}
	var files []debrid.DownloadFile
	if err := c.walk(ctx, g.root, "", 0, &files); err != nil {
		return nil, err
	}
	if finished == len(g.members) && len(files) < len(g.members) {
		return nil, fmt.Errorf("the folder holds %d of its %d files", len(files), len(g.members))
	}
	return files, nil
}

// folderIDs is the cloud folder and every folder below it.
func (c *client) folderIDs(ctx context.Context, root string) (map[string]bool, error) {
	ids := map[string]bool{root: true}
	queue := []string{root}
	for depth := 0; len(queue) > 0; depth++ {
		if depth > maxFolderDepth {
			return nil, fmt.Errorf("folders nested more than %d deep", maxFolderDepth)
		}
		var next []string
		for _, id := range queue {
			var listing struct {
				Content []item `json:"content"`
			}
			if err := c.get(ctx, "/folder/list", url.Values{"id": {id}}, &listing); err != nil {
				return nil, err
			}
			for _, e := range listing.Content {
				if e.Type == "folder" && !ids[e.ID] {
					ids[e.ID] = true
					next = append(next, e.ID)
				}
			}
		}
		queue = next
	}
	return ids, nil
}

// deleteGroup removes a folder import: its transfers, which take their files
// with them, and its folder.
//
// A transfer whose file now sits outside this folder is left alone. That
// happens when the same Mega folder is imported again while this one is still
// on the account: the later import moves the file into its own folder, and the
// transfer belongs to it from then on.
func (c *client) deleteGroup(ctx context.Context, g group) error {
	defer c.forgetListing()
	transfers, err := c.fetchTransfers(ctx)
	if err != nil {
		return fmt.Errorf("premiumize: delete: %w", err)
	}
	byID := make(map[string]transfer, len(transfers))
	for _, t := range transfers {
		byID[t.ID] = t
	}
	// If the folder itself is gone, so are the files that were in it.
	inTree, treeErr := c.folderIDs(ctx, g.root)

	var firstErr error
	for _, m := range g.members {
		t, ok := byID[m.transfer]
		if !ok {
			continue
		}
		if treeErr == nil && t.complete() && t.FileID != nil && *t.FileID != "" {
			if it, err := c.itemDetails(ctx, *t.FileID); err == nil && !inTree[it.FolderID] {
				continue
			}
		}
		if err := c.post(ctx, "/transfer/delete", url.Values{"id": {m.transfer}}, nil); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if treeErr == nil {
		if err := c.post(ctx, "/folder/delete", url.Values{"id": {g.root}}, nil); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return fmt.Errorf("premiumize: delete: %w", firstErr)
	}
	return nil
}
