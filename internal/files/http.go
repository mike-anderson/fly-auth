package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"time"

	"fly-auth/internal/spriteapi"
)

const (
	// callTimeout bounds a single API call, which may have to wake a cold
	// sprite.
	callTimeout = 20 * time.Second
	// writeTimeout bounds an upload, which streams a whole file over the
	// browser's link rather than one API round trip.
	writeTimeout = 10 * time.Minute
	maxJSONBody  = 1 << 20
)

// HTTPClient talks to the Sprites filesystem API over HTTPS.
type HTTPClient struct {
	spriteapi.Endpoint

	// http serves the JSON endpoints; dialHTTP carries the watch upgrade and
	// is pinned to HTTP/1.1 (see spriteapi.WSTransport).
	http     *http.Client
	dialHTTP *http.Client
}

var _ Client = (*HTTPClient)(nil)

// NewHTTPClient builds a client for base. Every request URL is derived from
// base and Go drops Authorization on a cross-host redirect, so the token never
// leaves base's own host.
func NewHTTPClient(base *url.URL, token string) *HTTPClient {
	return &HTTPClient{
		Endpoint: spriteapi.NewEndpoint(base, token),
		http:     &http.Client{},
		dialHTTP: &http.Client{Transport: spriteapi.WSTransport()},
	}
}

func (c *HTTPClient) newRequest(ctx context.Context, method, sprite, suffix string, query url.Values, body io.Reader) (*http.Request, error) {
	target := c.URL(spriteapi.SpritePath(sprite, suffix), query)
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, err
	}
	c.Authorize(req.Header)
	return req, nil
}

// List returns the directory at name, or the single entry when name is a file.
func (c *HTTPClient) List(ctx context.Context, sprite, name string) (*Listing, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	req, err := c.newRequest(ctx, http.MethodGet, sprite, "/fs/list", url.Values{"path": {name}}, nil)
	if err != nil {
		return nil, err
	}
	listing, err := do[Listing](c, req, name, "list")
	if err != nil {
		return nil, err
	}
	if listing.Entries == nil {
		listing.Entries = []Entry{}
	}
	return listing, nil
}

// Read streams the file at name. The body is not read here and carries no
// timeout of its own, so a large file streams for as long as ctx allows.
func (c *HTTPClient) Read(ctx context.Context, sprite, name string) (io.ReadCloser, int64, error) {
	req, err := c.newRequest(ctx, http.MethodGet, sprite, "/fs/read", url.Values{"path": {name}}, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", name, err)
	}
	if err := statusError(resp, name); err != nil {
		resp.Body.Close()
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// Write stores body at name. The API creates missing parent directories and
// picks the mode itself, so neither is sent.
func (c *HTTPClient) Write(ctx context.Context, sprite, name string, body io.Reader, size int64) (*WriteResult, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()

	req, err := c.newRequest(ctx, http.MethodPut, sprite, "/fs/write", url.Values{"path": {name}}, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if size >= 0 {
		req.ContentLength = size
	}
	return do[WriteResult](c, req, name, "write")
}

// Mkdir creates name and its parents, and is a no-op when name is already a
// directory. The API has no mkdir call, so a placeholder file is written —
// which creates the parents — and removed again.
func (c *HTTPClient) Mkdir(ctx context.Context, sprite, name string) error {
	listing, err := c.List(ctx, sprite, name)
	var apiErr *Error
	switch {
	case err == nil && listing.IsFile():
		return badRequest(name, "EEXIST", "file exists")
	case err == nil:
		// Writing into a directory that exists would delete a real file if the
		// placeholder name collided, and touch the directory for nothing.
		return nil
	case !errors.As(err, &apiErr) || !apiErr.IsNotFound():
		// Only a 404 proves the path is absent. A 502 or a timeout says
		// nothing, and must never be answered with a placeholder write.
		return err
	}
	placeholder := path.Join(name, placeholderName())
	if _, err := c.Write(ctx, sprite, placeholder, bytes.NewReader(nil), 0); err != nil {
		return err
	}
	return c.Delete(ctx, sprite, placeholder, false)
}

// placeholderName is random so the file Mkdir deletes again can never be one
// the sprite already had.
func placeholderName() string {
	var raw [8]byte
	// crypto/rand.Read fills raw or panics; it cannot fail here.
	_, _ = rand.Read(raw[:])
	return ".mkdir-" + hex.EncodeToString(raw[:])
}

// Delete removes name, or its whole subtree when recursive.
func (c *HTTPClient) Delete(ctx context.Context, sprite, name string, recursive bool) error {
	payload := struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
	}{name, recursive}
	result, err := c.mutate(ctx, http.MethodDelete, sprite, "/fs/delete", name, "delete", payload)
	if err != nil {
		return err
	}
	if result.Count == 0 {
		return nothing(name, "deleted")
	}
	return nil
}

// Rename moves source to dest.
func (c *HTTPClient) Rename(ctx context.Context, sprite, source, dest string) error {
	payload := struct {
		Source string `json:"source"`
		Dest   string `json:"dest"`
	}{source, dest}
	_, err := c.mutate(ctx, http.MethodPost, sprite, "/fs/rename", source, "rename", payload)
	return err
}

// Copy duplicates source at dest, subtree included.
func (c *HTTPClient) Copy(ctx context.Context, sprite, source, dest string) error {
	payload := struct {
		Source    string `json:"source"`
		Dest      string `json:"dest"`
		Recursive bool   `json:"recursive"`
	}{source, dest, true}
	_, err := c.mutate(ctx, http.MethodPost, sprite, "/fs/copy", source, "copy", payload)
	return err
}

// Chmod sets the mode of name, which is an octal string with or without a
// leading zero.
func (c *HTTPClient) Chmod(ctx context.Context, sprite, name, mode string, recursive bool) error {
	payload := struct {
		Path      string `json:"path"`
		Mode      string `json:"mode"`
		Recursive bool   `json:"recursive"`
	}{name, mode, recursive}
	result, err := c.mutate(ctx, http.MethodPost, sprite, "/fs/chmod", name, "chmod", payload)
	if err != nil {
		return err
	}
	if result.Count == 0 {
		return nothing(name, "changed")
	}
	return nil
}

// countResult keeps only the count from a mutating answer; the affected-path
// lists are discarded.
type countResult struct {
	Count int `json:"count"`
}

// mutate sends payload as JSON to a mutating endpoint. The path travels in the
// body; asRoot/workingDir are deliberately never sent.
func (c *HTTPClient) mutate(ctx context.Context, method, sprite, suffix, name, op string, payload any) (*countResult, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("%s %s: encode: %w", op, name, err)
	}
	req, err := c.newRequest(ctx, method, sprite, suffix, nil, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = int64(len(encoded))
	return do[countResult](c, req, name, op)
}

// do runs req and decodes a 2xx JSON body into T. op and name name the call in
// wrapped transport and decode errors; a non-2xx answer is returned unwrapped
// as *Error so a caller can type-assert it without errors.As.
func do[T any](c *HTTPClient, req *http.Request, name, op string) (*T, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", op, name, err)
	}
	defer resp.Body.Close()
	if err := statusError(resp, name); err != nil {
		return nil, err
	}
	var out T
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBody)).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s %s: decode: %w", op, name, err)
	}
	return &out, nil
}

// apiError is the JSON body of a non-2xx answer.
type apiError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	Path  string `json:"path"`
}

// statusError returns a *Error for a non-2xx response, consuming its body.
func statusError(resp *http.Response, name string) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	out := &Error{Status: resp.StatusCode, Path: name, Message: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody))
	if err != nil {
		return out
	}
	var decoded apiError
	if json.Unmarshal(body, &decoded) != nil || decoded.Error == "" {
		return out
	}
	out.Message = decoded.Error
	out.Code = decoded.Code
	if decoded.Path != "" {
		out.Path = decoded.Path
	}
	return out
}
