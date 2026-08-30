// Package files reads and writes a sprite's filesystem through the Sprites API
// (docs/FILES_API.md).
package files

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Entry is one directory member. The JSON tags are the Sprites API's own, so a
// listing can be relayed to the browser unchanged.
type Entry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Type is "file" or "directory"; the API does not distinguish symlinks.
	Type string `json:"type"`
	Size int64  `json:"size"`
	// Mode is an octal string without a leading zero, e.g. "644".
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
}

// Listing is the answer to a list call. A file path lists as itself.
type Listing struct {
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
	Count   int     `json:"count"`
}

// IsFile reports whether the listing is a stat of a file rather than a
// directory: the API answers both with the same shape, and a file's only
// entry is the listed path itself.
func (l *Listing) IsFile() bool {
	return len(l.Entries) == 1 && !l.Entries[0].IsDir && l.Entries[0].Path == l.Path
}

// WriteResult is the answer to a write call.
type WriteResult struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mode string `json:"mode"`
}

// Error is a non-2xx answer from the API, decoded from {"error","code","path"}.
type Error struct {
	Status  int
	Code    string
	Path    string
	Message string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("sprite fs: %s (%s, HTTP %d)", e.Message, e.Code, e.Status)
	}
	return fmt.Sprintf("sprite fs: %s (HTTP %d)", e.Message, e.Status)
}

// IsNotFound reports whether the path does not exist.
func (e *Error) IsNotFound() bool { return e.Status == 404 }

// notFound is the API's answer to a list or read of a missing path.
func notFound(name string) *Error {
	return &Error{Status: http.StatusNotFound, Path: name, Message: fmt.Sprintf("open %s: no such file or directory", name)}
}

// nothing reports a mutation that matched no path. Delete and chmod answer 200
// with count 0 instead of an error status, so the count is mapped here.
func nothing(name, what string) *Error {
	return &Error{Status: http.StatusNotFound, Path: name, Message: "nothing " + what}
}

// badRequest reports a path the filesystem itself refuses, carrying the errno
// name the API would send.
func badRequest(name, code, message string) *Error {
	return &Error{Status: http.StatusBadRequest, Code: code, Path: name, Message: message}
}

// Watcher delivers the events of one subscription. It is read by a single
// goroutine and must be closed by the caller; Next returns io.EOF once the
// subscription has ended.
type Watcher interface {
	Next(ctx context.Context) (Event, error)
	Close() error
}

// Client is the slice of the Sprites filesystem API the file explorer needs.
type Client interface {
	// List returns the directory at path, or the single entry when path is a
	// file. Entries is never nil.
	List(ctx context.Context, sprite, path string) (*Listing, error)
	// Read streams a file. size is the Content-Length or -1. The caller closes
	// body.
	Read(ctx context.Context, sprite, path string) (body io.ReadCloser, size int64, err error)
	// Write stores body at path, creating missing parent directories (the API
	// does this itself). size is the known length or -1.
	Write(ctx context.Context, sprite, path string, body io.Reader, size int64) (*WriteResult, error)
	// Mkdir creates a directory and its parents, and does nothing when path is
	// already a directory.
	Mkdir(ctx context.Context, sprite, path string) error
	// Delete removes a file, or a directory when recursive.
	Delete(ctx context.Context, sprite, path string, recursive bool) error
	Rename(ctx context.Context, sprite, source, dest string) error
	// Copy duplicates source at dest, subtree included.
	Copy(ctx context.Context, sprite, source, dest string) error
	// Chmod sets the mode of path, an octal string like "644" or "0644".
	Chmod(ctx context.Context, sprite, path, mode string, recursive bool) error
	// Watch subscribes to changes under path. The caller must Close the
	// returned Watcher.
	Watch(ctx context.Context, sprite, path string, recursive bool) (Watcher, error)
}
