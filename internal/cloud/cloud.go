// Package cloud gives access to Google Drive and OneDrive through one
// interface. A Connector only issues read requests: changes go through a
// Volume, confined to a mounted folder.
package cloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Errors callers act upon. Any other error is temporary or unexpected.
var (
	ErrNotFound      = errors.New("cloud: object not found or no longer accessible")
	ErrRevoked       = errors.New("cloud: the account must be connected again")
	ErrCursorInvalid = errors.New("cloud: change cursor is no longer valid")
	ErrTooLarge      = errors.New("cloud: content exceeds the size limit")
	ErrForbidden     = errors.New("cloud: content cannot be downloaded")
	ErrToken         = errors.New("cloud: token refresh failed")
)

// RateLimitError asks to wait before the next request.
type RateLimitError struct{ After time.Duration }

func (e *RateLimitError) Error() string { return fmt.Sprintf("cloud: rate limited for %s", e.After) }

// Item is a file or a folder.
type Item struct {
	ID, ParentID, Name string
	Folder             bool
	// Removed marks items deleted, trashed, or that are mere shortcuts.
	Removed bool
	// Version changes with the content. Change feeds may leave it empty.
	Version  string
	Size     int64 // -1 if unknown.
	Modified time.Time
	URL      string
	// Extension is shown to clients, Format is what Read returns ("" if the
	// content cannot be read).
	Extension, Format string
	MIME              string
	// ETag is only needed to change the item just read, hence never stored.
	ETag string `json:"-"`
	// past is the provider's identifier of a former version, listed by Versions.
	// It is empty for the current one.
	past string
}

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

// Connector reads one drive.
type Connector interface {
	// Get returns an item. "root" designates the root folder.
	Get(ctx context.Context, id string) (Item, error)
	// Children calls fn for each page of direct children of a folder.
	Children(ctx context.Context, id string, fn func([]Item) error) error
	// Cursor returns the current position in the change feed.
	Cursor(ctx context.Context) (string, error)
	// Changes returns the changes of the whole drive since a cursor.
	Changes(ctx context.Context, cursor string) (items []Item, next string, err error)
	// Read returns the content of a file in its Format.
	Read(ctx context.Context, it Item, max int64) ([]byte, error)
	// Stream returns the content of a file as it is stored, from an offset,
	// which native documents do not have. The caller must close it, and end
	// the context of a transfer that stalls.
	Stream(ctx context.Context, it Item, offset int64) (io.ReadCloser, error)
	// Versions lists the versions of a file just returned by Get, which is the
	// first one, then the former ones that the provider still holds, newest first.
	Versions(ctx context.Context, it Item) ([]Version, error)
	// Identity describes the owner of the drive and returns the drive ID, empty
	// for Google. The description of a OneDrive owner is not unique.
	Identity(ctx context.Context) (owner, driveID string, err error)
}

// Open returns the connector of a provider. driveID is ignored by Google; when
// empty, OneDrive uses the main drive of the account.
func Open(provider string, tokens oauth2.TokenSource, driveID string) (Connector, error) {
	c := &client{http: &http.Client{Timeout: 3 * time.Minute, CheckRedirect: dropToken}, tokens: tokens}
	switch provider {
	case manifest.ProviderGoogleDrive:
		c.base, c.upload = GoogleAPI, GoogleUpload
		return &google{c}, nil
	case manifest.ProviderOneDrive:
		c.base = GraphAPI
		return &onedrive{client: c, drive: driveID}, nil
	}
	return nil, fmt.Errorf("unknown provider %q", provider)
}

// API addresses. Variables only so that tests can replace them.
var (
	GoogleAPI    = "https://www.googleapis.com/drive/v3"
	GoogleUpload = "https://www.googleapis.com/upload/drive/v3"
	GraphAPI     = "https://graph.microsoft.com/v1.0"
	// RetryUnit is the base of the exponential backoff.
	RetryUnit = time.Second
)

const (
	maxAttempts = 5
	maxWait     = 60 * time.Second
	maxJSON     = 32 << 20
)

type client struct {
	http   *http.Client
	tokens oauth2.TokenSource
	base   string
	upload string // Where Google receives contents.
}

// dropToken keeps the token from following a redirect to another server.
func dropToken(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
		req.Header.Del("Authorization")
	}
	return nil
}

// apiError is an unsuccessful HTTP answer. Its body is not kept, because it
// may contain file names.
type apiError struct {
	status int
	reason string
	after  time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("cloud: HTTP %d %s", e.status, e.reason)
}

func (e *apiError) limited() bool {
	return e.status == http.StatusTooManyRequests || e.status == http.StatusForbidden &&
		(strings.HasSuffix(e.reason, "ateLimitExceeded") || e.reason == "activityLimitReached")
}

// get sends an authenticated GET and retries temporary failures. The token is
// set on the first request only, whereas an oauth2.Transport would also send
// it to the hosts a download redirects to.
func (c *client) get(ctx context.Context, target string, header http.Header) (*http.Response, error) {
	if !strings.HasPrefix(target, c.base+"/") {
		return nil, errors.New("cloud: refusing to send a token to another host")
	}
	for attempt := 1; ; attempt++ {
		res, err := c.once(ctx, http.MethodGet, target, header, nil)
		if err == nil || ctx.Err() != nil || errors.Is(err, ErrRevoked) {
			return res, err
		}
		wait := RetryUnit<<(attempt-1) + time.Duration(rand.Int64N(int64(RetryUnit)))
		var api *apiError
		if errors.As(err, &api) {
			switch {
			case api.limited():
				wait = max(wait, api.after)
				if attempt == maxAttempts || wait > maxWait {
					return nil, &RateLimitError{After: max(wait, 30*RetryUnit)}
				}
			case api.status == http.StatusNotFound:
				return nil, errors.Join(ErrNotFound, err)
			case api.status < 500 && api.status != http.StatusRequestTimeout:
				return nil, err
			default:
				wait = max(wait, min(api.after, maxWait))
			}
		}
		if attempt == maxAttempts {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *client) once(ctx context.Context, method, target string, header http.Header, body []byte) (*http.Response, error) {
	tok, err := c.tokens.Token()
	if err != nil {
		return nil, tokenError(err)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	res, err := c.http.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // The address may hold a temporary credential.
		}
		return nil, fmt.Errorf("cloud: request failed: %w", err)
	}
	if res.StatusCode == http.StatusOK || method != http.MethodGet && res.StatusCode/100 == 2 ||
		res.StatusCode == http.StatusPartialContent && header.Get("Range") != "" {
		return res, nil
	}
	defer res.Body.Close()
	e := &apiError{status: res.StatusCode}
	if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && s > 0 {
		e.after = time.Duration(s) * time.Second
	}
	var failure struct {
		Error struct {
			Code   any
			Errors []struct{ Reason string }
		}
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&failure) == nil {
		if len(failure.Error.Errors) > 0 {
			e.reason = failure.Error.Errors[0].Reason
		} else if s, ok := failure.Error.Code.(string); ok {
			e.reason = s
		}
	}
	return nil, e
}

// tokenError recognizes a consent that was withdrawn or has expired.
func tokenError(err error) error {
	var r *oauth2.RetrieveError
	if errors.As(err, &r) {
		if r.ErrorCode == "invalid_grant" {
			return ErrRevoked
		}
		return fmt.Errorf("%w: %s", ErrToken, r.ErrorCode)
	}
	return fmt.Errorf("%w: %w", ErrToken, err)
}

func (c *client) json(ctx context.Context, target string, out any) error {
	res, err := c.get(ctx, target, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(io.LimitReader(res.Body, maxJSON)).Decode(out)
}

func (c *client) bytes(ctx context.Context, target string, limit int64) ([]byte, error) {
	res, err := c.get(ctx, target, nil)
	if err != nil {
		return nil, contentError(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

// stream is not bounded in time: a player reads at its own pace.
func (c *client) stream(ctx context.Context, target string, offset int64) (io.ReadCloser, error) {
	header := http.Header{}
	if offset > 0 {
		header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	patient, long := *c, *c.http
	long.Timeout, patient.http = 0, &long
	res, err := patient.get(ctx, target, header)
	if err != nil {
		return nil, contentError(err)
	}
	if res.StatusCode == http.StatusPartialContent {
		if !strings.HasPrefix(res.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)) {
			err = errors.New("cloud: unexpected range")
		}
	} else { // The whole content.
		_, err = io.CopyN(io.Discard, res.Body, offset)
	}
	if err != nil {
		res.Body.Close()
		return nil, err
	}
	return res.Body, nil
}

// contentError recognizes the contents that a provider refuses to send.
func contentError(err error) error {
	var api *apiError
	if errors.As(err, &api) && api.status < 500 {
		if api.reason == "exportSizeLimitExceeded" {
			return ErrTooLarge
		}
		if api.status == http.StatusForbidden {
			return errors.Join(ErrForbidden, err)
		}
	}
	return err
}

var formatByMIME = map[string]string{
	"application/pdf": "pdf",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": "docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":       "xlsx",
	"text/markdown": "md", "text/csv": "csv", "text/plain": "txt",
}

// format gives the extension of a file, or guesses it for a name without one.
func format(name, mime string) (extension, format string) {
	extension = extract.Ext(name)
	if f := formatByMIME[mime]; f == "pdf" || f == "docx" || f == "xlsx" || extension == "" && f != "" {
		return extension, f
	}
	if extension == "" {
		// Unknown content without extension: only its bytes can tell.
		return "", "txt"
	}
	return extension, extension
}
