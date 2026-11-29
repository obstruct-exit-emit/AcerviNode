// Package mega reads the tree of a public Mega folder: its name, its layout and
// its files' names and sizes.
//
// A debrid service given a Mega folder link answers with a flat list of file
// links and nothing more. Premiumize's API, its published spec and its own
// website all treat a folder that way. Mega's own API lists a public folder for
// its public id alone; the names come back encrypted with the key from the
// link, which is used here and never sent anywhere. JDownloader keeps a
// folder's layout the same way.
package mega

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// DefaultAPI is Mega's API endpoint.
const DefaultAPI = "https://g.api.mega.co.nz/cs"

// Link is a public folder link.
type Link struct {
	FolderID string // the folder's public id
	Key      string // the folder key as written in the link (base64url)
	// Node is a subfolder, or with the older link form possibly a file, that
	// the link points at inside the folder. Empty for the folder itself.
	Node string
}

var (
	modernLink = regexp.MustCompile(`^https?://(?:www\.)?mega(?:\.co)?\.nz/folder/([\w-]+)#([\w=-]+)(?:/folder/([\w-]+))?/?$`)
	legacyLink = regexp.MustCompile(`^https?://(?:www\.)?mega(?:\.co)?\.nz/#F!([\w-]+)!([\w=-]+)(?:!([\w-]+))?/?$`)
)

// ParseFolderLink recognises a public folder link: https://mega.nz/folder/ID#KEY,
// optionally ending /folder/NODE for a subfolder, and the older
// https://mega.nz/#F!ID!KEY form, whose optional !NODE may name a subfolder or
// a file. mega.co.nz is accepted too. A link to one file of a folder
// (.../file/NODE) is not a folder link.
func ParseFolderLink(raw string) (Link, bool) {
	s := strings.TrimSpace(raw)
	for _, re := range []*regexp.Regexp{modernLink, legacyLink} {
		if m := re.FindStringSubmatch(s); m != nil {
			return Link{FolderID: m[1], Key: m[2], Node: m[3]}, true
		}
	}
	return Link{}, false
}

// FileLink is the link for one file of the folder, the form debrid services
// take.
func (l Link) FileLink(handle string) string {
	return "https://mega.nz/folder/" + l.FolderID + "#" + l.Key + "/file/" + handle
}

// Node is one file or folder.
type Node struct {
	Handle string
	Parent string
	Folder bool
	Name   string
	Size   int64 // files only
}

// Tree is what lies below Root, the folder (or file) the link points at.
type Tree struct {
	Root  Node
	nodes map[string]Node
}

// maxDepth bounds a path. No real folder nests anywhere near it, and it stops
// a malformed listing from looping.
const maxDepth = 64

// Path is handle's path below the root: "" for the root itself, and false for
// a node that is not below it.
func (t Tree) Path(handle string) (string, bool) {
	var parts []string
	for range maxDepth {
		if handle == t.Root.Handle {
			for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
				parts[i], parts[j] = parts[j], parts[i]
			}
			return strings.Join(parts, "/"), true
		}
		n, ok := t.nodes[handle]
		if !ok {
			return "", false
		}
		parts = append(parts, n.Name)
		handle = n.Parent
	}
	return "", false
}

// Files lists the files below the root, shallowest first, then by path.
func (t Tree) Files() []Node { return t.below(false) }

// Folders lists the folders below the root, each after its parent.
func (t Tree) Folders() []Node { return t.below(true) }

func (t Tree) below(folders bool) []Node {
	type entry struct {
		node Node
		path string
	}
	var found []entry
	for h, n := range t.nodes {
		if n.Folder != folders || h == t.Root.Handle {
			continue
		}
		if p, ok := t.Path(h); ok {
			found = append(found, entry{n, p})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		di, dj := strings.Count(found[i].path, "/"), strings.Count(found[j].path, "/")
		if di != dj {
			return di < dj
		}
		return found[i].path < found[j].path
	})
	out := make([]Node, len(found))
	for i, e := range found {
		out[i] = e.node
	}
	return out
}

// rawNode is one entry of a listing, as Mega sends it.
type rawNode struct {
	Handle string `json:"h"`
	Parent string `json:"p"`
	Type   int    `json:"t"`
	Size   int64  `json:"s"`
	Key    string `json:"k"`
	Attrs  string `json:"a"`
}

// List fetches the folder's listing from Mega and decrypts its names with the
// link's key. Only the folder's public id is sent.
func List(ctx context.Context, client *http.Client, apiURL string, l Link) (Tree, error) {
	master, err := decode(l.Key)
	if err != nil || len(master) != 16 {
		return Tree{}, errors.New("mega: the key in the folder link is not valid")
	}
	q := url.Values{"id": {"1"}, "n": {l.FolderID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"?"+q.Encode(),
		strings.NewReader(`[{"a":"f","c":1,"r":1}]`))
	if err != nil {
		return Tree{}, fmt.Errorf("mega: list folder: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Tree{}, fmt.Errorf("mega: list folder: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Tree{}, fmt.Errorf("mega: list folder: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return Tree{}, fmt.Errorf("mega: list folder: %w", err)
	}
	if code, ok := errorCode(data); ok {
		return Tree{}, codeError(code)
	}
	var answers []struct {
		Nodes []rawNode `json:"f"`
	}
	if err := json.Unmarshal(data, &answers); err != nil || len(answers) != 1 {
		return Tree{}, errors.New("mega: list folder: unexpected answer")
	}

	t := Tree{nodes: make(map[string]Node, len(answers[0].Nodes))}
	for _, r := range answers[0].Nodes {
		if r.Type != 0 && r.Type != 1 {
			continue
		}
		n, err := decryptNode(master, r)
		if err != nil {
			return Tree{}, errors.New("mega: could not read the folder's names; is the key in the link complete?")
		}
		t.nodes[n.Handle] = n
	}

	if l.Node != "" {
		root, ok := t.nodes[l.Node]
		if !ok {
			return Tree{}, errors.New("mega: the link points at something that is not in the folder")
		}
		t.Root = root
		return t, nil
	}
	var tops []Node
	for _, n := range t.nodes {
		if _, ok := t.nodes[n.Parent]; !ok {
			tops = append(tops, n)
		}
	}
	if len(tops) != 1 || !tops[0].Folder {
		return Tree{}, errors.New("mega: could not tell which folder the link is for")
	}
	t.Root = tops[0]
	return t, nil
}

// errorCode recognises Mega's error answer: a bare negative number, or one
// alone in an array.
func errorCode(data []byte) (int, bool) {
	var n int
	if json.Unmarshal(data, &n) == nil {
		return n, true
	}
	var arr []json.RawMessage
	if json.Unmarshal(data, &arr) == nil && len(arr) == 1 && json.Unmarshal(arr[0], &n) == nil {
		return n, true
	}
	return 0, false
}

func codeError(code int) error {
	switch code {
	case -9:
		return errors.New("mega: the folder does not exist, or the link is wrong")
	case -11:
		return errors.New("mega: access to the folder was refused")
	case -3, -4, -6, -18:
		return fmt.Errorf("mega: busy (error %d), try again shortly", code)
	}
	return fmt.Errorf("mega: error %d", code)
}

// decryptNode reads one node's name. A node's key is encrypted with the
// folder key (AES-ECB); a file's is 32 bytes whose halves XOR to its AES key.
// The name is in its attributes, AES-CBC with a zero IV, as "MEGA{json}".
func decryptNode(master []byte, r rawNode) (Node, error) {
	attrs, err := decode(r.Attrs)
	if err != nil {
		return Node{}, err
	}
	for entry := range strings.SplitSeq(r.Key, "/") {
		_, enc, ok := strings.Cut(entry, ":")
		if !ok {
			continue
		}
		raw, err := decode(enc)
		if err != nil {
			continue
		}
		key, err := ecbDecrypt(master, raw)
		if err != nil {
			continue
		}
		switch {
		case r.Type == 0 && len(key) == 32:
			folded := make([]byte, 16)
			for i := range folded {
				folded[i] = key[i] ^ key[i+16]
			}
			key = folded
		case r.Type == 1 && len(key) == 16:
		default:
			continue
		}
		name, err := decryptName(key, attrs)
		if err != nil {
			continue
		}
		return Node{Handle: r.Handle, Parent: r.Parent, Folder: r.Type == 1, Name: name, Size: r.Size}, nil
	}
	return Node{}, errors.New("no usable key")
}

func decryptName(key, data []byte) (string, error) {
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return "", errors.New("bad attributes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(plain, data)
	plain = bytes.TrimRight(plain, "\x00")
	if !bytes.HasPrefix(plain, []byte("MEGA{")) {
		return "", errors.New("bad attributes")
	}
	var attrs struct {
		Name string `json:"n"`
	}
	if err := json.Unmarshal(plain[len("MEGA"):], &attrs); err != nil || attrs.Name == "" {
		return "", errors.New("bad attributes")
	}
	return attrs.Name, nil
}

func ecbDecrypt(key, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, errors.New("bad key length")
	}
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += aes.BlockSize {
		block.Decrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
	}
	return out, nil
}

// decode reads Mega's unpadded base64url, tolerating padding and the standard
// alphabet.
func decode(s string) ([]byte, error) {
	s = strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(s), "=")
	return base64.RawURLEncoding.DecodeString(s)
}
