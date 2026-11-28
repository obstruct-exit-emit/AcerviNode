package debrid

import "testing"

// Every known provider type is registered, keyed or not, so a slot with no
// credentials must not be chosen over one that has them when the default does
// not do a kind. Registration is alphabetical, which put an empty premiumize
// slot ahead of a configured torbox for usenet.
func TestDefaultFallThroughPrefersAConfiguredProvider(t *testing.T) {
	r := NewRegistry()

	// alldebrid: the default, configured, torrents only.
	at := NewDynamicTorrentProvider("alldebrid")
	r.Register("alldebrid", at, nil, nil)

	// premiumize: an empty slot for every kind.
	r.Register("premiumize", NewDynamicTorrentProvider("premiumize"), NewDynamicUsenetProvider("premiumize"), NewDynamicWebDownloadProvider("premiumize"))

	// torbox: configured.
	tu := NewDynamicUsenetProvider("torbox")
	tu.Set(configuredUsenet{})
	tw := NewDynamicWebDownloadProvider("torbox")
	tw.Set(configuredWebDL{})
	r.Register("torbox", nil, tu, tw)

	if got := r.DefaultNameFor(KindUsenet); got != "torbox" {
		t.Errorf("DefaultNameFor(usenet) = %q, want torbox", got)
	}
	if got := r.DefaultUsenet(); got != tu {
		t.Errorf("DefaultUsenet() = %v, want torbox's", got.Name())
	}
	if got := r.DefaultWebDL(); got != tw {
		t.Errorf("DefaultWebDL() = %v, want torbox's", got.Name())
	}

	// With nothing configured for a kind, a slot is still returned, as before.
	tu.Set(nil)
	if got := r.DefaultNameFor(KindUsenet); got != "premiumize" {
		t.Errorf("DefaultNameFor(usenet) with no key anywhere = %q, want premiumize", got)
	}

	// An explicit default is honoured even before it has a key.
	r.SetDefault("premiumize")
	if got := r.DefaultNameFor(KindWebDL); got != "premiumize" {
		t.Errorf("DefaultNameFor(webdl) = %q, want the chosen default", got)
	}
}

type configuredUsenet struct{ UsenetProvider }

type configuredWebDL struct{ WebDownloadProvider }
