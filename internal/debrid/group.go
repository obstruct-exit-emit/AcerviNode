package debrid

// GroupedDownloads is implemented by a provider whose one download can stand
// for several items on the account: a folder added file by file, for one.
//
// Members names those items for id, and nothing for an ordinary id. The
// provider's listing still shows each item, so the importer takes them out of
// it and puts the download's own status in its place (see
// internal/importer.foldGroups). Left in, they would be adopted as downloads
// of their own, and the download itself would look as if it had vanished.
type GroupedDownloads interface {
	Members(id ProviderDownloadID) []ProviderDownloadID
}
