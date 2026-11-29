package debrid

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrNoProvider is returned by a Dynamic*Provider's methods when no
// underlying provider has been configured yet — e.g. before a TorBox API key
// has ever been set via the settings API.
var ErrNoProvider = errors.New("debrid: no provider configured")

// ErrRateLimited is a sentinel a concrete provider's error chain should
// include (via errors.Is/%w, not necessarily be) whenever a call failed
// specifically because the provider rate-limited the request — as opposed
// to any other failure. Provider-agnostic on purpose: internal/importer
// checks for this via errors.Is to back off its own polling specifically
// for a rate limit, without needing to know which concrete provider (or
// concrete error type, e.g. torbox.APIError) produced it — see
// docs/providers.md for the concrete torbox.APIError.Unwrap wiring.
var ErrRateLimited = errors.New("debrid: provider rate limit exceeded")

// ErrHostNotSupported is a sentinel a concrete provider's error chain should
// map its "I don't handle this file host" rejection onto, so callers can
// tell it apart from a transient failure without knowing any provider's
// vocabulary.
//
// The distinction matters because the two want opposite responses: a
// transient failure should be retried against the same provider, while an
// unsupported host never will be and is worth trying elsewhere. Which
// hosts a service covers varies a lot — and, on AllDebrid, varies by plan —
// so with several providers configured one of them may well take a link
// another refuses.
//
// Only meaningful for web downloads. A magnet or an NZB isn't tied to a
// file host, so no other kind can produce this.
var ErrHostNotSupported = errors.New("debrid: provider does not support this file host")

// ErrTorrentInfoUnsupported marks a provider that offers no metadata preview
// at all, as opposed to one that tried and failed. Callers use it to keep
// looking: a torrent's name, size and files are properties of the torrent,
// not of an account, so any provider offering the lookup answers the same —
// and a provider that simply lacks the feature has said nothing about the
// torrent.
var ErrTorrentInfoUnsupported = errors.New("debrid: provider does not support torrent info previews")

// ContainerError is an AddLink of a link that stands for several others, such
// as a folder. Nothing was added. An add returns one id, so the caller adds
// each of Links itself.
type ContainerError struct {
	Links []string
}

func (e *ContainerError) Error() string {
	return fmt.Sprintf("debrid: this holds %d links, each of which has to be added on its own", len(e.Links))
}

// ErrCacheCheckUnsupported is a CheckCached that cannot be answered, as
// opposed to one answering "not cached". The preview endpoints report it as
// unsupported, so the add form says nothing rather than "not cached".
var ErrCacheCheckUnsupported = errors.New("debrid: provider cannot check whether this is cached")

// DynamicTorrentProvider implements TorrentProvider by delegating to
// whichever provider is currently set, so it can be swapped at runtime (see
// the settings API in internal/api) without restarting the process or
// re-registering any HTTP routes. name is fixed at construction — it
// describes the provider *slot* ("torbox"), not the specific credentialed
// instance, so it stays valid even before Set has ever been called.
type DynamicTorrentProvider struct {
	name  string
	mu    sync.RWMutex
	inner TorrentProvider
	// listCache is shared by every caller holding this wrapper —
	// internal/importer's poll and the compat shims' reactive refreshes —
	// so one fetch per interval serves all of them. See ListCached.
	listCache ListCache
}

// NewDynamicTorrentProvider creates a wrapper with no provider configured
// yet; Set must be called before any other method succeeds.
func NewDynamicTorrentProvider(name string) *DynamicTorrentProvider {
	return &DynamicTorrentProvider{name: name}
}

// Set atomically swaps the underlying provider.
func (d *DynamicTorrentProvider) Set(p TorrentProvider) {
	d.mu.Lock()
	d.inner = p
	d.mu.Unlock()
}

// Configured reports whether Set has been called with a non-nil provider.
func (d *DynamicTorrentProvider) Configured() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.inner != nil
}

func (d *DynamicTorrentProvider) current() (TorrentProvider, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.inner == nil {
		return nil, ErrNoProvider
	}
	return d.inner, nil
}

func (d *DynamicTorrentProvider) Name() string { return d.name }

func (d *DynamicTorrentProvider) AddMagnet(ctx context.Context, magnetURI string, opts AddOptions) (ProviderDownloadID, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.AddMagnet(ctx, magnetURI, opts)
}

func (d *DynamicTorrentProvider) AddTorrentFile(ctx context.Context, filename string, data []byte, opts AddOptions) (ProviderDownloadID, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.AddTorrentFile(ctx, filename, data, opts)
}

func (d *DynamicTorrentProvider) Status(ctx context.Context, id ProviderDownloadID) (DownloadStatus, error) {
	p, err := d.current()
	if err != nil {
		return DownloadStatus{}, err
	}
	return p.Status(ctx, id)
}

func (d *DynamicTorrentProvider) List(ctx context.Context) ([]DownloadStatus, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.List(ctx)
}

// ListCached is List through the shared cache, and is what every periodic
// caller should use — see ListCache for why. The returned time is when the
// underlying provider call was *started*, which for a reused response is
// the original call's start time, not now: database.RefreshFromProvider
// gates its writes on that timestamp, so reporting a reused response as
// current would let it overwrite fresher state that landed in between.
//
// List itself is deliberately left uncached: it's part of the TorrentProvider
// interface, and a caller holding only that interface has nowhere to put
// the fetch timestamp this returns.
func (d *DynamicTorrentProvider) ListCached(ctx context.Context) ([]DownloadStatus, time.Time, error) {
	return d.listCache.List(ctx, d.List)
}

// ListFresh is ListCached without reading the cache — it always fetches,
// and stores the result for everyone else. See ListCache.Refresh.
func (d *DynamicTorrentProvider) ListFresh(ctx context.Context) ([]DownloadStatus, time.Time, error) {
	return d.listCache.Refresh(ctx, d.List)
}

// SetListCacheTTL retunes the shared cache — see ListCache.SetTTL.
func (d *DynamicTorrentProvider) SetListCacheTTL(ttl time.Duration) {
	d.listCache.SetTTL(ttl)
}

func (d *DynamicTorrentProvider) Files(ctx context.Context, id ProviderDownloadID) ([]DownloadFile, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.Files(ctx, id)
}

func (d *DynamicTorrentProvider) RequestDownloadLink(ctx context.Context, id ProviderDownloadID, fileID string) (string, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.RequestDownloadLink(ctx, id, fileID)
}

func (d *DynamicTorrentProvider) RequestZipDownloadLink(ctx context.Context, id ProviderDownloadID) (string, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.RequestZipDownloadLink(ctx, id)
}

func (d *DynamicTorrentProvider) Delete(ctx context.Context, id ProviderDownloadID, deleteFiles bool) error {
	p, err := d.current()
	if err != nil {
		return err
	}
	return p.Delete(ctx, id, deleteFiles)
}

func (d *DynamicTorrentProvider) CheckCached(ctx context.Context, hashes []string) (map[string]bool, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.CheckCached(ctx, hashes)
}

// Account satisfies debrid.AccountProvider by delegating to the current
// inner provider, if it happens to implement AccountProvider too — reuses
// this wrapper's existing live-swap machinery rather than needing a whole
// separate DynamicAccountProvider just for one read-only call.
func (d *DynamicTorrentProvider) Account(ctx context.Context) (AccountStatus, error) {
	p, err := d.current()
	if err != nil {
		return AccountStatus{}, err
	}
	ap, ok := p.(AccountProvider)
	if !ok {
		return AccountStatus{}, fmt.Errorf("debrid: provider %q does not support account status", d.name)
	}
	return ap.Account(ctx)
}

// TorrentInfo satisfies debrid.TorrentInfoProvider by delegating to the
// current inner provider, if it happens to implement TorrentInfoProvider too
// — same type-assertion-through-the-live-swap approach as Account above.
func (d *DynamicTorrentProvider) TorrentInfo(ctx context.Context, hash string) (TorrentInfo, error) {
	p, err := d.current()
	if err != nil {
		return TorrentInfo{}, err
	}
	tip, ok := p.(TorrentInfoProvider)
	if !ok {
		return TorrentInfo{}, fmt.Errorf("%q: %w", d.name, ErrTorrentInfoUnsupported)
	}
	return tip.TorrentInfo(ctx, hash)
}

// DynamicUsenetProvider is DynamicTorrentProvider's counterpart for
// UsenetProvider — see its docs for the rationale.
type DynamicUsenetProvider struct {
	name  string
	mu    sync.RWMutex
	inner UsenetProvider
	// listCache is shared by every caller holding this wrapper —
	// internal/importer's poll and the compat shims' reactive refreshes —
	// so one fetch per interval serves all of them. See ListCached.
	listCache ListCache
}

func NewDynamicUsenetProvider(name string) *DynamicUsenetProvider {
	return &DynamicUsenetProvider{name: name}
}

func (d *DynamicUsenetProvider) Set(p UsenetProvider) {
	d.mu.Lock()
	d.inner = p
	d.mu.Unlock()
}

func (d *DynamicUsenetProvider) Configured() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.inner != nil
}

func (d *DynamicUsenetProvider) current() (UsenetProvider, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.inner == nil {
		return nil, ErrNoProvider
	}
	return d.inner, nil
}

func (d *DynamicUsenetProvider) Name() string { return d.name }

func (d *DynamicUsenetProvider) AddNZBFile(ctx context.Context, filename string, data []byte, opts AddOptions) (ProviderDownloadID, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.AddNZBFile(ctx, filename, data, opts)
}

func (d *DynamicUsenetProvider) AddNZBURL(ctx context.Context, url string, opts AddOptions) (ProviderDownloadID, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.AddNZBURL(ctx, url, opts)
}

func (d *DynamicUsenetProvider) Status(ctx context.Context, id ProviderDownloadID) (DownloadStatus, error) {
	p, err := d.current()
	if err != nil {
		return DownloadStatus{}, err
	}
	return p.Status(ctx, id)
}

func (d *DynamicUsenetProvider) List(ctx context.Context) ([]DownloadStatus, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.List(ctx)
}

// ListCached is List through the shared cache, and is what every periodic
// caller should use — see ListCache for why. The returned time is when the
// underlying provider call was *started*, which for a reused response is
// the original call's start time, not now: database.RefreshFromProvider
// gates its writes on that timestamp, so reporting a reused response as
// current would let it overwrite fresher state that landed in between.
//
// List itself is deliberately left uncached: it's part of the UsenetProvider
// interface, and a caller holding only that interface has nowhere to put
// the fetch timestamp this returns.
func (d *DynamicUsenetProvider) ListCached(ctx context.Context) ([]DownloadStatus, time.Time, error) {
	return d.listCache.List(ctx, d.List)
}

// Account satisfies AccountProvider by delegating to the current inner
// provider, if it implements it — same type-assertion-through-the-live-swap
// approach as DynamicTorrentProvider.Account. Present on every wrapper
// because an account belongs to the provider, not to one kind: a provider
// that doesn't do torrents still has a plan and an expiry worth reporting.
func (d *DynamicUsenetProvider) Account(ctx context.Context) (AccountStatus, error) {
	p, err := d.current()
	if err != nil {
		return AccountStatus{}, err
	}
	ap, ok := p.(AccountProvider)
	if !ok {
		return AccountStatus{}, fmt.Errorf("debrid: provider %q does not support account status", d.name)
	}
	return ap.Account(ctx)
}

// ListFresh is ListCached without reading the cache — it always fetches,
// and stores the result for everyone else. See ListCache.Refresh.
func (d *DynamicUsenetProvider) ListFresh(ctx context.Context) ([]DownloadStatus, time.Time, error) {
	return d.listCache.Refresh(ctx, d.List)
}

// SetListCacheTTL retunes the shared cache — see ListCache.SetTTL.
func (d *DynamicUsenetProvider) SetListCacheTTL(ttl time.Duration) {
	d.listCache.SetTTL(ttl)
}

func (d *DynamicUsenetProvider) Files(ctx context.Context, id ProviderDownloadID) ([]DownloadFile, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.Files(ctx, id)
}

func (d *DynamicUsenetProvider) RequestDownloadLink(ctx context.Context, id ProviderDownloadID, fileID string) (string, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.RequestDownloadLink(ctx, id, fileID)
}

func (d *DynamicUsenetProvider) RequestZipDownloadLink(ctx context.Context, id ProviderDownloadID) (string, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.RequestZipDownloadLink(ctx, id)
}

func (d *DynamicUsenetProvider) Delete(ctx context.Context, id ProviderDownloadID, deleteFiles bool) error {
	p, err := d.current()
	if err != nil {
		return err
	}
	return p.Delete(ctx, id, deleteFiles)
}

func (d *DynamicUsenetProvider) CheckCached(ctx context.Context, hashes []string) (map[string]bool, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.CheckCached(ctx, hashes)
}

// DynamicWebDownloadProvider is DynamicTorrentProvider's counterpart for
// WebDownloadProvider — see its docs for the rationale.
type DynamicWebDownloadProvider struct {
	name  string
	mu    sync.RWMutex
	inner WebDownloadProvider
	// listCache is shared by every caller holding this wrapper —
	// internal/importer's poll and the compat shims' reactive refreshes —
	// so one fetch per interval serves all of them. See ListCached.
	listCache ListCache
}

func NewDynamicWebDownloadProvider(name string) *DynamicWebDownloadProvider {
	return &DynamicWebDownloadProvider{name: name}
}

func (d *DynamicWebDownloadProvider) Set(p WebDownloadProvider) {
	d.mu.Lock()
	d.inner = p
	d.mu.Unlock()
}

func (d *DynamicWebDownloadProvider) Configured() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.inner != nil
}

func (d *DynamicWebDownloadProvider) current() (WebDownloadProvider, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.inner == nil {
		return nil, ErrNoProvider
	}
	return d.inner, nil
}

func (d *DynamicWebDownloadProvider) Name() string { return d.name }

func (d *DynamicWebDownloadProvider) AddLink(ctx context.Context, link string, opts AddOptions) (ProviderDownloadID, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.AddLink(ctx, link, opts)
}

func (d *DynamicWebDownloadProvider) Status(ctx context.Context, id ProviderDownloadID) (DownloadStatus, error) {
	p, err := d.current()
	if err != nil {
		return DownloadStatus{}, err
	}
	return p.Status(ctx, id)
}

func (d *DynamicWebDownloadProvider) List(ctx context.Context) ([]DownloadStatus, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.List(ctx)
}

// ListCached is List through the shared cache, and is what every periodic
// caller should use — see ListCache for why. The returned time is when the
// underlying provider call was *started*, which for a reused response is
// the original call's start time, not now: database.RefreshFromProvider
// gates its writes on that timestamp, so reporting a reused response as
// current would let it overwrite fresher state that landed in between.
//
// List itself is deliberately left uncached: it's part of the WebDownloadProvider
// interface, and a caller holding only that interface has nowhere to put
// the fetch timestamp this returns.
func (d *DynamicWebDownloadProvider) ListCached(ctx context.Context) ([]DownloadStatus, time.Time, error) {
	return d.listCache.List(ctx, d.List)
}

// Account satisfies AccountProvider by delegating to the current inner
// provider, if it implements it — same type-assertion-through-the-live-swap
// approach as DynamicTorrentProvider.Account. Present on every wrapper
// because an account belongs to the provider, not to one kind: a provider
// that doesn't do torrents still has a plan and an expiry worth reporting.
func (d *DynamicWebDownloadProvider) Account(ctx context.Context) (AccountStatus, error) {
	p, err := d.current()
	if err != nil {
		return AccountStatus{}, err
	}
	ap, ok := p.(AccountProvider)
	if !ok {
		return AccountStatus{}, fmt.Errorf("debrid: provider %q does not support account status", d.name)
	}
	return ap.Account(ctx)
}

// ListFresh is ListCached without reading the cache — it always fetches,
// and stores the result for everyone else. See ListCache.Refresh.
func (d *DynamicWebDownloadProvider) ListFresh(ctx context.Context) ([]DownloadStatus, time.Time, error) {
	return d.listCache.Refresh(ctx, d.List)
}

// SetListCacheTTL retunes the shared cache — see ListCache.SetTTL.
func (d *DynamicWebDownloadProvider) SetListCacheTTL(ttl time.Duration) {
	d.listCache.SetTTL(ttl)
}

func (d *DynamicWebDownloadProvider) Files(ctx context.Context, id ProviderDownloadID) ([]DownloadFile, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.Files(ctx, id)
}

func (d *DynamicWebDownloadProvider) RequestDownloadLink(ctx context.Context, id ProviderDownloadID, fileID string) (string, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.RequestDownloadLink(ctx, id, fileID)
}

func (d *DynamicWebDownloadProvider) RequestZipDownloadLink(ctx context.Context, id ProviderDownloadID) (string, error) {
	p, err := d.current()
	if err != nil {
		return "", err
	}
	return p.RequestZipDownloadLink(ctx, id)
}

func (d *DynamicWebDownloadProvider) Delete(ctx context.Context, id ProviderDownloadID, deleteFiles bool) error {
	p, err := d.current()
	if err != nil {
		return err
	}
	return p.Delete(ctx, id, deleteFiles)
}

func (d *DynamicWebDownloadProvider) CheckCached(ctx context.Context, hashes []string) (map[string]bool, error) {
	p, err := d.current()
	if err != nil {
		return nil, err
	}
	return p.CheckCached(ctx, hashes)
}

// Members satisfies GroupedDownloads for whichever provider is current, and
// answers nothing for one that has no grouped downloads.
func (d *DynamicWebDownloadProvider) Members(id ProviderDownloadID) []ProviderDownloadID {
	p, err := d.current()
	if err != nil {
		return nil
	}
	if g, ok := p.(GroupedDownloads); ok {
		return g.Members(id)
	}
	return nil
}
