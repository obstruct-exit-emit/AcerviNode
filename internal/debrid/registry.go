package debrid

import "sync"

// Registry is every configured provider, indexed by name.
//
// Each Dynamic*Provider stays exactly what it was — the swappable slot for
// one provider's credentials, and the owner of that provider's shared
// listing cache (see ListCache). What changes is that there can now be more
// than one of them per kind, so "which provider" is a lookup rather than a
// field.
//
// A provider registers only the kinds it actually supports: TorBox happens
// to do all three, but a torrent-only service registers just the torrent
// wrapper and is simply absent from the usenet and webdl maps. That is why
// the accessors return a typed pointer rather than an interface — a nil
// *DynamicTorrentProvider stored in an interface is not a nil interface,
// and every caller here decides what to do when a provider isn't there.
//
// Deliberately knows nothing about database.Kind: internal/debrid sits
// below internal/database, and taking a Kind here would invert that. Callers
// already switch on kind for their own reasons and pick the accessor.
type Registry struct {
	mu      sync.RWMutex
	torrent map[string]*DynamicTorrentProvider
	usenet  map[string]*DynamicUsenetProvider
	webdl   map[string]*DynamicWebDownloadProvider
	// order is registration order, so Names and any iteration built on it
	// are stable rather than following Go's randomised map order. Callers
	// surface this to users (GET /api/v1/providers), where a list that
	// reshuffles between requests would be its own small bug.
	order []string
	// fallback is the provider new downloads go to when nothing else
	// decides — see Default. Set explicitly; otherwise the first registered
	// provider, so a single-provider install needs no configuration at all.
	fallback string
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		torrent: map[string]*DynamicTorrentProvider{},
		usenet:  map[string]*DynamicUsenetProvider{},
		webdl:   map[string]*DynamicWebDownloadProvider{},
	}
}

// Register adds a provider under name, for whichever kinds it supports.
// Pass nil for a kind this provider can't do. Registering the same name
// twice replaces its wrappers but keeps its position in the ordering.
func (r *Registry) Register(name string, t *DynamicTorrentProvider, u *DynamicUsenetProvider, w *DynamicWebDownloadProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, seen := r.indexOf(name); !seen {
		r.order = append(r.order, name)
	}
	if t != nil {
		r.torrent[name] = t
	}
	if u != nil {
		r.usenet[name] = u
	}
	if w != nil {
		r.webdl[name] = w
	}
	if r.fallback == "" {
		r.fallback = name
	}
}

// SetKinds replaces exactly which kinds a registered provider serves,
// removing the wrapper for any kind passed as nil.
//
// Distinct from Register, which only ever adds: passing nil there means
// "leave this kind alone", which is what startup wants when a provider
// simply has no such service. Turning a kind *off* at runtime needs the
// opposite, and doing it by Unregister-then-Register would briefly drop the
// provider from every kind — including ones still in flight — and lose its
// position in the ordering.
//
// The name keeps its place in order even with every kind removed, so an
// entry with everything disabled still lists in the settings API and can be
// switched back on.
func (r *Registry) SetKinds(name string, t *DynamicTorrentProvider, u *DynamicUsenetProvider, w *DynamicWebDownloadProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, seen := r.indexOf(name); !seen {
		r.order = append(r.order, name)
	}
	setOrDelete(r.torrent, name, t)
	setOrDelete(r.usenet, name, u)
	setOrDelete(r.webdl, name, w)
	if r.fallback == "" {
		r.fallback = name
	}
}

// setOrDelete stores p under name, or removes the entry when p is nil.
// Generic over the three wrapper types, which share no interface — and
// deliberately shouldn't, since a nil typed pointer in an interface is not
// a nil interface and that distinction is what every accessor here relies
// on.
func setOrDelete[T any](m map[string]*T, name string, p *T) {
	if p == nil {
		delete(m, name)
		return
	}
	m[name] = p
}

// Unregister removes a provider entirely — for one deleted at runtime
// through the settings API. Safe to call for a name that isn't registered.
//
// If the removed provider was the default, the fallback moves to whatever
// is registered first, so an add immediately afterwards still resolves
// somewhere rather than failing on a name that no longer exists.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.torrent, name)
	delete(r.usenet, name)
	delete(r.webdl, name)
	if i, ok := r.indexOf(name); ok {
		r.order = append(r.order[:i], r.order[i+1:]...)
	}
	if r.fallback == name {
		r.fallback = ""
		if len(r.order) > 0 {
			r.fallback = r.order[0]
		}
	}
}

// indexOf reports a name's position in order. Callers hold r.mu.
func (r *Registry) indexOf(name string) (int, bool) {
	for i, n := range r.order {
		if n == name {
			return i, true
		}
	}
	return 0, false
}

// Torrent returns the named provider's torrent wrapper, or nil if that
// provider isn't registered or doesn't do torrents.
func (r *Registry) Torrent(name string) *DynamicTorrentProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.torrent[name]
}

// Usenet is Torrent's usenet counterpart.
func (r *Registry) Usenet(name string) *DynamicUsenetProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.usenet[name]
}

// WebDL is Torrent's web-download counterpart.
func (r *Registry) WebDL(name string) *DynamicWebDownloadProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.webdl[name]
}

// SetDefault names the provider new downloads go to when nothing else
// decides. A name that isn't registered is ignored rather than erroring:
// this is driven by a persisted setting, and a provider named there may
// simply not be configured any more.
func (r *Registry) SetDefault(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.indexOf(name); ok {
		r.fallback = name
	}
}

// Default is the provider name new downloads go to — see SetDefault. Empty
// only when nothing is registered at all.
func (r *Registry) Default() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.fallback
}

// DefaultTorrent is the torrent provider a new download goes to: the
// configured default when it supports torrents, otherwise the first
// registered provider that does.
//
// The fallback matters because "default provider" is one setting across
// every kind, while providers differ in what they support. Making
// alldebrid the default would otherwise break usenet outright — its adds
// would resolve to a provider with no usenet service and fail, even with a
// usenet-capable provider configured right beside it. Found live doing
// exactly that.
func (r *Registry) DefaultTorrent() *DynamicTorrentProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.torrent[defaultName(r, r.torrent)]
}

// DefaultUsenet is DefaultTorrent's usenet counterpart.
func (r *Registry) DefaultUsenet() *DynamicUsenetProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.usenet[defaultName(r, r.usenet)]
}

// DefaultWebDL is DefaultTorrent's web-download counterpart.
func (r *Registry) DefaultWebDL() *DynamicWebDownloadProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.webdl[defaultName(r, r.webdl)]
}

// defaultName resolves one kind. In order: the default, if it does the kind
// and has credentials; the first provider that does and has them; the default
// anyway; the first that does the kind at all.
//
// Every known provider type is registered, keyed or not, and a fresh install's
// default is simply whichever registered first. Without the credential checks
// an empty slot takes adds from a working account: a key pasted into a running
// instance left every *arr add failing until a restart.
//
// Only resolution is affected. The default setting itself (Default) is left
// alone, so keying that provider brings adds straight back to it. Callers hold
// r.mu.
func defaultName[P interface{ Configured() bool }](r *Registry, wrappers map[string]P) string {
	chosen, hasKind := wrappers[r.fallback]
	if hasKind && chosen.Configured() {
		return r.fallback
	}
	first := ""
	for _, n := range r.order {
		p, ok := wrappers[n]
		if !ok {
			continue
		}
		if p.Configured() {
			return n
		}
		if first == "" {
			first = n
		}
	}
	if hasKind {
		return r.fallback
	}
	return first
}

// DefaultNameFor is which provider name DefaultTorrent and friends resolve
// to for a kind — what an add records against the download, so everything
// afterwards routes back to the same account.
func (r *Registry) DefaultNameFor(kind Kind) string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	switch kind {
	case KindTorrent:
		return defaultName(r, r.torrent)
	case KindUsenet:
		return defaultName(r, r.usenet)
	case KindWebDL:
		return defaultName(r, r.webdl)
	}
	return ""
}

// Kind is which sort of download a lookup is about. Deliberately declared
// here rather than taken from internal/database: that package sits above
// this one, and importing it would invert the layering.
type Kind string

const (
	KindTorrent Kind = "torrent"
	KindUsenet  Kind = "usenet"
	KindWebDL   Kind = "webdl"
)

// Names lists every registered provider in registration order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// TorrentNames lists the registered providers that support torrents, in
// registration order — for the polling loops, which need every provider of
// a kind rather than one.
func (r *Registry) TorrentNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.namesWith(func(n string) bool { _, ok := r.torrent[n]; return ok })
}

// UsenetNames is TorrentNames' usenet counterpart.
func (r *Registry) UsenetNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.namesWith(func(n string) bool { _, ok := r.usenet[n]; return ok })
}

// WebDLNames is TorrentNames' web-download counterpart.
func (r *Registry) WebDLNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.namesWith(func(n string) bool { _, ok := r.webdl[n]; return ok })
}

// namesWith filters order by keep, preserving it. Callers hold r.mu.
func (r *Registry) namesWith(keep func(string) bool) []string {
	var out []string
	for _, n := range r.order {
		if keep(n) {
			out = append(out, n)
		}
	}
	return out
}
