// Package megatest serves a public folder listing the way Mega does, encrypted
// with a known key, for tests. Nothing outside tests imports it.
package megatest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Node is one file or folder to serve.
type Node struct {
	Handle string
	Parent string
	Folder bool
	Name   string
	Size   int64
}

// Folder is a served listing.
type Folder struct {
	URL      string // the API endpoint to point a client at
	FolderID string
	Key      string // the folder key, as it would appear in the link
	// Requests holds every request's URL and body, to check what was sent.
	Requests []string
}

// Serve answers folderID's listing with nodes, encrypted with a key derived
// from folderID. A request for any other folder gets Mega's "not found".
func Serve(t testing.TB, folderID string, nodes []Node) *Folder {
	t.Helper()
	master := derive("master " + folderID)[:16]
	f := &Folder{FolderID: folderID, Key: base64.RawURLEncoding.EncodeToString(master)}

	encoded := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		var key, attrKey []byte
		if n.Folder {
			key = derive("folder " + n.Handle)[:16]
			attrKey = key
		} else {
			key = derive("file " + n.Handle)
			attrKey = make([]byte, 16)
			for i := range attrKey {
				attrKey[i] = key[i] ^ key[i+16]
			}
		}
		name, _ := json.Marshal(map[string]string{"n": n.Name})
		entry := map[string]any{
			"h": n.Handle,
			"p": n.Parent,
			"t": map[bool]int{false: 0, true: 1}[n.Folder],
			"k": "root:" + base64.RawURLEncoding.EncodeToString(ecb(master, key)),
			"a": base64.RawURLEncoding.EncodeToString(cbc(attrKey, append([]byte("MEGA"), name...))),
		}
		if !n.Folder {
			entry["s"] = n.Size
		}
		encoded = append(encoded, entry)
	}
	listing, _ := json.Marshal([]map[string]any{{"f": encoded}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.Requests = append(f.Requests, r.URL.String()+" "+string(body))
		if r.URL.Query().Get("n") != folderID {
			w.Write([]byte("[-9]"))
			return
		}
		w.Write(listing)
	}))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

func derive(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

func ecb(key, data []byte) []byte {
	block, _ := aes.NewCipher(key)
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += aes.BlockSize {
		block.Encrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
	}
	return out
}

func cbc(key, data []byte) []byte {
	if rem := len(data) % aes.BlockSize; rem != 0 {
		data = append(data, make([]byte, aes.BlockSize-rem)...)
	}
	block, _ := aes.NewCipher(key)
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(out, data)
	return out
}
