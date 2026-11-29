package premiumize

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/acervinode/acervinode/internal/debrid"
	"github.com/acervinode/acervinode/internal/mega"
	"github.com/acervinode/acervinode/internal/torrentfile"
)

// common is what the three kinds do identically.
type common struct {
	c    *client
	name string
}

func (p common) Name() string { return p.name }

func (p common) Files(ctx context.Context, id debrid.ProviderDownloadID) ([]debrid.DownloadFile, error) {
	return p.c.files(ctx, id)
}

func (p common) RequestDownloadLink(ctx context.Context, _ debrid.ProviderDownloadID, fileID string) (string, error) {
	return p.c.link(ctx, fileID)
}

func (p common) RequestZipDownloadLink(ctx context.Context, id debrid.ProviderDownloadID) (string, error) {
	return p.c.zipLink(ctx, id)
}

// Delete ignores deleteFiles: Premiumize offers no way to keep the files of a
// deleted transfer.
func (p common) Delete(ctx context.Context, id debrid.ProviderDownloadID, _ bool) error {
	return p.c.delete(ctx, id)
}

func (p common) Status(ctx context.Context, id debrid.ProviderDownloadID) (debrid.DownloadStatus, error) {
	st, err := p.c.statusByID(ctx, id)
	if err != nil {
		return debrid.DownloadStatus{}, fmt.Errorf("premiumize: status: %w", err)
	}
	return st, nil
}

func (p common) list(ctx context.Context, kind sourceKind) ([]debrid.DownloadStatus, error) {
	out, err := p.c.list(ctx, kind)
	if err != nil {
		return nil, fmt.Errorf("premiumize: list: %w", err)
	}
	return out, nil
}

// errLinkCheck is why usenet and web downloads have no cache check: the caller
// supplies an MD5 of the link, and cache/check, which takes the link itself,
// answered false for every one tried, including links this account had already
// downloaded. Saying "not cached" would be a claim nothing supports.
var errLinkCheck = fmt.Errorf("premiumize: links cannot be checked: %w", debrid.ErrCacheCheckUnsupported)

// notCached starts every hash at false.
func notCached(hashes []string) map[string]bool {
	out := make(map[string]bool, len(hashes))
	for _, h := range hashes {
		out[strings.ToLower(h)] = false
	}
	return out
}

// Provider, UsenetProvider and WebDownloadProvider are one account seen three
// ways. They share a client so the account's single transfer list, and what has
// been learned about each transfer, is not fetched three times over.
type (
	Provider            struct{ common }
	UsenetProvider      struct{ common }
	WebDownloadProvider struct{ common }
)

var (
	_ debrid.TorrentProvider     = (*Provider)(nil)
	_ debrid.AccountProvider     = (*Provider)(nil)
	_ debrid.TorrentInfoProvider = (*Provider)(nil)
	_ debrid.UsenetProvider      = (*UsenetProvider)(nil)
	_ debrid.WebDownloadProvider = (*WebDownloadProvider)(nil)
	_ debrid.GroupedDownloads    = (*WebDownloadProvider)(nil)
)

// NewProviders builds the three providers for one account. name is the registry
// entry, so two Premiumize accounts stay distinct.
func NewProviders(name, apiKey string, opts ...Option) (*Provider, *UsenetProvider, *WebDownloadProvider) {
	base := common{c: newClient(apiKey, opts...), name: name}
	return &Provider{base}, &UsenetProvider{base}, &WebDownloadProvider{base}
}

func (p *Provider) AddMagnet(ctx context.Context, magnetURI string, _ debrid.AddOptions) (debrid.ProviderDownloadID, error) {
	return p.c.createFromLink(ctx, magnetURI)
}

func (p *Provider) AddTorrentFile(ctx context.Context, filename string, data []byte, _ debrid.AddOptions) (debrid.ProviderDownloadID, error) {
	id, err := p.c.createFromFile(ctx, filename, data)
	if err == nil {
		p.c.rememberUpload(string(id), torrentfile.Name(data))
	}
	return id, err
}

func (p *Provider) List(ctx context.Context) ([]debrid.DownloadStatus, error) {
	return p.list(ctx, kindTorrent)
}

// CheckCached takes infohashes. Premiumize calls its cache best-effort.
func (p *Provider) CheckCached(ctx context.Context, hashes []string) (map[string]bool, error) {
	result := notCached(hashes)
	if len(hashes) == 0 {
		return result, nil
	}
	var out struct {
		Response []bool `json:"response"`
	}
	if err := p.c.post(ctx, "/cache/check", url.Values{"items[]": hashes}, &out); err != nil {
		return nil, fmt.Errorf("premiumize: check cached: %w", err)
	}
	for i, h := range hashes {
		if i < len(out.Response) {
			result[strings.ToLower(h)] = out.Response[i]
		}
	}
	return result, nil
}

// TorrentInfo previews a cached torrent: its name and files, without adding it.
//
// Only cached ones. Premiumize has no lookup of the BitTorrent network, and
// asking directdl about anything else just fails. directdl was not seen to
// touch the fair-use allowance. Premiumize reports no seeders or peers here.
func (p *Provider) TorrentInfo(ctx context.Context, hash string) (debrid.TorrentInfo, error) {
	var check struct {
		Response []bool    `json:"response"`
		Filename []*string `json:"filename"`
	}
	if err := p.c.post(ctx, "/cache/check", url.Values{"items[]": {hash}}, &check); err != nil {
		return debrid.TorrentInfo{}, fmt.Errorf("premiumize: preview: %w", err)
	}
	if len(check.Response) == 0 || !check.Response[0] {
		return debrid.TorrentInfo{}, errors.New("premiumize can only preview torrents it already has cached")
	}
	var out struct {
		Content []struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"content"`
	}
	if err := p.c.post(ctx, "/transfer/directdl", url.Values{"src": {"magnet:?xt=urn:btih:" + hash}}, &out); err != nil {
		return debrid.TorrentInfo{}, fmt.Errorf("premiumize: preview: %w", err)
	}
	info := debrid.TorrentInfo{Hash: hash}
	if len(check.Filename) > 0 && check.Filename[0] != nil {
		info.Name = *check.Filename[0]
	}
	for _, f := range out.Content {
		info.Files = append(info.Files, debrid.TorrentInfoFile{Path: f.Path, SizeBytes: f.Size})
		info.SizeBytes += f.Size
	}
	return info, nil
}

// Account reports the plan and its expiry.
func (p *Provider) Account(ctx context.Context) (debrid.AccountStatus, error) {
	var out struct {
		PremiumUntil *int64 `json:"premium_until"` // null on a free account
	}
	if err := p.c.get(ctx, "/account/info", nil, &out); err != nil {
		return debrid.AccountStatus{}, fmt.Errorf("premiumize: account: %w", err)
	}
	status := debrid.AccountStatus{PlanName: "Free"}
	if out.PremiumUntil != nil && *out.PremiumUntil > 0 {
		until := time.Unix(*out.PremiumUntil, 0).UTC()
		status.PremiumExpiresAt = until.Format(time.RFC3339)
		if until.After(time.Now()) {
			status.PlanName, status.IsSubscribed = "Premium", true
		}
	}
	return status, nil
}

// nzbFileName is the upload name, which is also what Premiumize calls the
// transfer.
func nzbFileName(filename, wanted string) string {
	name := strings.TrimSpace(wanted)
	if name == "" {
		name = filename
	}
	if !strings.HasSuffix(strings.ToLower(name), ".nzb") {
		name += ".nzb"
	}
	return name
}

// AddNZBFile uploads an NZB.
//
// Premiumize sometimes refuses one whose exact contents it has had before,
// whatever the file is called, including after that transfer is deleted. Other
// times it accepts a repeat as a second transfer; the rule was not worked out.
// On a refusal, a copy that is still listed is handed back by its id, which is
// how a repeated torrent add behaves.
func (p *UsenetProvider) AddNZBFile(ctx context.Context, filename string, data []byte, opts debrid.AddOptions) (debrid.ProviderDownloadID, error) {
	id, err := p.c.createFromFile(ctx, nzbFileName(filename, opts.Name), data)
	if !alreadyAdded(err) {
		return id, err
	}
	existing, findErr := p.c.findNZB(ctx, data)
	if findErr != nil {
		return "", fmt.Errorf("premiumize: add: looking for the copy already added: %w", findErr)
	}
	if existing != "" {
		return existing, nil
	}
	return "", fmt.Errorf("premiumize: add: this NZB was downloaded on this account before, no copy is still listed, and Premiumize refuses to add it again: %w", err)
}

// alreadyAdded matches on the message: the code is the same "transient_error"
// that unrelated failures use.
func alreadyAdded(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && strings.Contains(strings.ToLower(apiErr.Message), "already added this nzb")
}

// maxNZBBytes bounds an NZB fetched by AddNZBURL.
const maxNZBBytes = 100 << 20

// AddNZBURL fetches the NZB here and uploads it. A link handed to Premiumize as
// is would be reported by /job/src as a plain link, so the transfer would be
// taken for a web download. The link may carry an indexer's API key, so no
// error includes it.
func (p *UsenetProvider) AddNZBURL(ctx context.Context, link string, opts debrid.AddOptions) (debrid.ProviderDownloadID, error) {
	ctx, cancel := context.WithTimeout(ctx, p.c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", errors.New("premiumize: add nzb url: not a usable link")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", transportError("fetch nzb", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("premiumize: fetch nzb: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxNZBBytes+1))
	if err != nil {
		return "", transportError("fetch nzb", err)
	}
	if len(data) > maxNZBBytes || !bytes.Contains(bytes.ToLower(data[:min(len(data), 4096)]), []byte("<nzb")) {
		return "", errors.New("premiumize: fetch nzb: the response is not an NZB")
	}
	// The native API passes the link itself as the name. The name becomes the
	// download's and its folder's, so a link, API key and all, must not be it.
	if strings.Contains(opts.Name, "://") {
		opts.Name = ""
	}
	return p.AddNZBFile(ctx, linkedFileName(resp), data, opts)
}

// linkedFileName names a fetched NZB: the Content-Disposition file name, as
// indexers and Prowlarr send, or else the last segment of the path. Never the
// query, which is where the API key is.
func linkedFileName(resp *http.Response) string {
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	if name == "" {
		name = resp.Request.URL.Path
	}
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if name == "." || name == "/" {
		return "download"
	}
	return name
}

func (p *UsenetProvider) List(ctx context.Context) ([]debrid.DownloadStatus, error) {
	return p.list(ctx, kindUsenet)
}

func (p *UsenetProvider) CheckCached(context.Context, []string) (map[string]bool, error) {
	return nil, errLinkCheck
}

// AddLink adds a hoster or direct link. A magnet is refused, as it would turn
// up in the torrent list instead. A Mega folder link is imported whole, laid
// out as on Mega -- see importFolder.
func (p *WebDownloadProvider) AddLink(ctx context.Context, link string, _ debrid.AddOptions) (debrid.ProviderDownloadID, error) {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(link)), "magnet:") {
		return "", errors.New("premiumize: add link: that is a magnet; add it as a torrent")
	}
	if l, ok := mega.ParseFolderLink(link); ok {
		return p.c.importFolder(ctx, l)
	}
	return p.c.createFromLink(ctx, link)
}

func (p *WebDownloadProvider) List(ctx context.Context) ([]debrid.DownloadStatus, error) {
	return p.list(ctx, kindWeb)
}

func (p *WebDownloadProvider) CheckCached(context.Context, []string) (map[string]bool, error) {
	return nil, errLinkCheck
}
