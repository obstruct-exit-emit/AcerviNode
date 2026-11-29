// Package premiumize implements the debrid interfaces against Premiumize.me.
//
// Every response shape and quirk noted here was observed against the live API;
// anything that was not is marked "not verified". See docs/providers.md.
package premiumize

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/acervinode/acervinode/internal/debrid"
	"github.com/acervinode/acervinode/internal/mega"
)

const (
	defaultBaseURL        = "https://www.premiumize.me/api"
	defaultRequestTimeout = 30 * time.Second
)

// APIError is a failure Premiumize reported. It answers HTTP 200 for ordinary
// failures, with {"status":"error","message":...,"code":...}.
//
// The code is a poor guide: a missing item and an unresolvable link both come
// back as "transient_error". Only the two codes mapped below are relied on.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("premiumize: %s (code %q, status %d)", e.Message, e.Code, e.StatusCode)
}

// Unwrap maps onto the debrid sentinels. Neither code was provoked live; both
// are from Premiumize's documentation.
func (e *APIError) Unwrap() error {
	switch {
	case e.StatusCode == http.StatusTooManyRequests || e.Code == "rate_limit_reached":
		return debrid.ErrRateLimited
	case e.Code == "service_unsupported":
		return debrid.ErrHostNotSupported
	}
	return nil
}

// Option configures a client.
type Option func(*client)

// WithBaseURL points the client somewhere else, for tests.
func WithBaseURL(u string) Option { return func(c *client) { c.baseURL = u } }

// WithMegaURL points folder imports at another Mega API, for tests.
func WithMegaURL(u string) Option { return func(c *client) { c.megaURL = u } }

// WithRequestTimeout bounds each API call.
func WithRequestTimeout(d time.Duration) Option { return func(c *client) { c.timeout = d } }

type client struct {
	baseURL string
	megaURL string
	apiKey  string
	timeout time.Duration
	http    *http.Client

	cache cache
}

func newClient(apiKey string, opts ...Option) *client {
	c := &client{
		baseURL: defaultBaseURL,
		megaURL: mega.DefaultAPI,
		apiKey:  apiKey,
		timeout: defaultRequestTimeout,
		// Redirects are never followed: /job/src answers with a redirect to a
		// magnet or to the original link, and the target is the answer.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// transportError drops the *url.Error wrapper, which quotes the whole request
// URL into messages that end up in logs and error_message.
func transportError(what string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("premiumize %s: %w", what, err)
}

// request performs one call. The key goes in the Authorization header and never
// in the URL.
func (c *client) request(ctx context.Context, method, path string, query url.Values, contentType string, body io.Reader, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return transportError(path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return transportError(path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return transportError(path, err)
	}

	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	jsonErr := json.Unmarshal(data, &env)
	// transfer/list entries have their own "message"; only the envelope's
	// status decides whether the call failed.
	if resp.StatusCode != http.StatusOK || (jsonErr == nil && env.Status == "error") {
		if env.Message == "" {
			env.Message = http.StatusText(resp.StatusCode)
		}
		return &APIError{StatusCode: resp.StatusCode, Code: env.Code, Message: env.Message}
	}
	if jsonErr != nil {
		return fmt.Errorf("premiumize %s: response was not JSON: %w", path, jsonErr)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("premiumize %s: decode response: %w", path, err)
	}
	return nil
}

func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.request(ctx, http.MethodGet, path, query, "", nil, out)
}

func (c *client) post(ctx context.Context, path string, form url.Values, out any) error {
	return c.request(ctx, http.MethodPost, path, nil, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), out)
}

// upload sends a .torrent or .nzb to transfer/create. The multipart field is
// "src", which the documentation does not say.
func (c *client) upload(ctx context.Context, filename string, data []byte, out any) error {
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	part, err := w.CreateFormFile("src", filename)
	if err != nil {
		return fmt.Errorf("premiumize: create form file: %w", err)
	}
	if _, err := part.Write(data); err != nil {
		return fmt.Errorf("premiumize: write form file: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("premiumize: close form: %w", err)
	}
	return c.request(ctx, http.MethodPost, "/transfer/create", nil, w.FormDataContentType(), body, out)
}

// jobSource asks what a transfer was created from. location is the redirect
// target (a magnet or a link); filename is the attachment name of an uploaded
// file. The body, the file itself, is not read.
func (c *client) jobSource(ctx context.Context, id string) (location, filename string, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/job/src?"+url.Values{"id": {id}}.Encode(), nil)
	if err != nil {
		return "", "", transportError("job source", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", transportError("job source", err)
	}
	defer resp.Body.Close()

	location = resp.Header.Get("Location")
	disposition := resp.Header.Get("Content-Disposition")
	if location == "" && disposition == "" {
		return "", "", &APIError{StatusCode: resp.StatusCode, Message: "no source reported for transfer " + id}
	}
	// The attachment name carries a signed-URL query after the real name, and
	// is not always escaped well enough for mime to parse.
	if _, params, perr := mime.ParseMediaType(disposition); perr == nil {
		filename = params["filename"]
	} else if _, after, ok := strings.Cut(disposition, `filename="`); ok {
		filename, _, _ = strings.Cut(after, `"`)
	}
	return location, filename, nil
}

// sourceIs reports whether an uploaded transfer was made from exactly data.
// /job/src returns an uploaded file byte for byte (observed with NZBs).
func (c *client) sourceIs(ctx context.Context, id string, data []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/job/src?"+url.Values{"id": {id}}.Encode(), nil)
	if err != nil {
		return false, transportError("job source", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return false, transportError("job source", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, nil
	}
	// One byte past the expected length is enough to tell a longer file apart.
	got, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(data))+1))
	if err != nil {
		return false, transportError("job source", err)
	}
	return bytes.Equal(got, data), nil
}
