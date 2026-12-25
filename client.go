package plexapi

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	slashpath "path"
	"strings"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/go/outbound/rest"
)

// Client is one Plex Media Server, read and changed with one user's token.
// Make it with [New]. It is safe for concurrent use once MaxListRows is set.
type Client struct {
	server *rest.Service
	again  func(masked.Secret) (*Client, error)
	token  masked.Secret

	// MaxListRows is how many rows a paged read, such as
	// [Client.WalkSectionItems], may gather before it stops on [StopRowLimit],
	// 200,000 unless it is changed before the first call.
	MaxListRows int64
}

// New is the Plex server at address: http or https, with the path a reverse
// proxy serves it under, such as /plex, if there is one. A refused address is
// [rest.ErrAddress] and a refused token [ErrKey]; neither error repeats what it
// refuses.
//
// client carries the requests, such as httpclient.New(30*time.Second), and
// bounds one try; put the budget of a whole call on its context. It must not
// try again by itself. opts change how a read is tried again, three times
// unless they say so. A write is sent once.
func New(address string, key masked.Secret, client *http.Client, opts ...httpclient.Option) (*Client, error) {
	server, err := connect(address, key, client, opts)
	if err != nil {
		return nil, err
	}
	again := func(key masked.Secret) (*Client, error) { return New(address, key, client, opts...) }
	return &Client{server: server, again: again, token: key, MaxListRows: 200_000}, nil
}

// connect is one server the token goes to, the media server or plex.tv.
func connect(address string, token masked.Secret, client *http.Client, opts []httpclient.Option) (*rest.Service, error) {
	if err := checkToken(token.Reveal()); err != nil {
		return nil, err
	}
	server, err := rest.New(address, client, func(r *http.Request) {
		pace(r.Context())
		r.Header.Set("X-Plex-Token", token.Reveal())
		if address == plexTV { // it answers in XML
			r.Header.Set("Accept", "application/xml")
		}
	})
	if err != nil {
		return nil, err
	}
	server.Retry = opts
	return server, nil
}

func checkToken(token string) error {
	if token == "" {
		return fmt.Errorf("%w is empty", ErrKey)
	}
	for i := range len(token) {
		if token[i] < 0x21 || token[i] > 0x7e {
			return fmt.Errorf("%w holds a space or a character that cannot be printed", ErrKey)
		}
	}
	return nil
}

// ForToken is the same server, with the same http.Client and connections, for
// another user's token. Plex records a track choice for the user whose token
// sent it, so change a user's tracks through their own Client.
func (c *Client) ForToken(token masked.Secret) (*Client, error) {
	user, err := c.again(token)
	if err != nil {
		return nil, err
	}
	user.MaxListRows = c.MaxListRows
	return user, nil
}

// Token is the token the Client sends, to compare it or to hand it to [NewTV].
func (c *Client) Token() masked.Secret { return c.token }

// Unencrypted reports whether the token crosses a network in the clear: http to
// anything but this machine or a container beside it. Say so once in the log.
func (c *Client) Unencrypted() bool { return c.server.Unencrypted() }

type paceKey struct{}

// Paced returns ctx carrying wait, which every try of a request under ctx
// calls first, with the context of the try. It blocks until the try may go or
// that context ends; the request then ends unsent, with the context's error.
// The nearest Paced decides, and Paced(ctx, nil) sends at once. wait may be
// called from several goroutines at once.
func Paced(ctx context.Context, wait func(context.Context)) context.Context {
	return context.WithValue(ctx, paceKey{}, wait)
}

func pace(ctx context.Context) {
	if wait, _ := ctx.Value(paceKey{}).(func(context.Context)); wait != nil {
		wait(ctx)
	}
}

// MC is the MediaContainer envelope Plex wraps every JSON answer in, for
// [Client.GetInto].
type MC[T any] struct {
	MediaContainer T `json:"MediaContainer"`
}

// GetInto reads a route this package has no call for, such as "/:/prefs". Its
// errors name the route, so one with a query is refused with [ErrArgument]: Plex
// takes the token there too. Read one item by its key with
// [Client.FetchMetadataByKey] instead, which checks that the answer holds it. An answer without the envelope is an
// *[rest.AnswerError].
func (c *Client) GetInto[T any](ctx context.Context, route string, out *MC[T]) error {
	if route != slashpath.Clean(route) || route[0] != '/' || strings.ContainsAny(route, "?#{") {
		return refuse("the route", "must be a plain path from / on, without a query")
	}
	mc, err := read[T](ctx, c, rest.Request{Route: route})
	if err != nil {
		return err
	}
	out.MediaContainer = *mc
	return nil
}

// FetchMetadata reads the items at from into a type of your own.
func (c *Client) FetchMetadata[T any](ctx context.Context, from Path) ([]T, error) {
	mc, err := read[metadata[T]](ctx, c, from.request)
	if err != nil {
		return nil, err
	}
	return mc.Rows, nil
}

// FetchMetadataByKey reads one item, of any kind, into a type of your own. An
// answer that does not hold key is an *[rest.AnswerError]. Neither that nor a
// 404 says that the item is gone: another server behind a wrong address answers
// the same (docs/how-it-works.md).
func (c *Client) FetchMetadataByKey[T any](ctx context.Context, key RatingKey) (*T, error) {
	if err := key.Validate(); err != nil {
		return nil, err
	}
	r := rest.Request{Route: "/library/metadata/{key}", Path: []string{key.String()}}
	mc, err := read[metadata[jsontext.Value]](ctx, c, r)
	if err != nil {
		return nil, err
	}
	for _, row := range mc.Rows {
		var named struct {
			RatingKey RatingKey `json:"ratingKey"`
		}
		if err := jsonx.Unmarshal(row, &named, len(row), jsontext.AllowInvalidUTF8(true)); err != nil || named.RatingKey != key {
			continue
		}
		item := new(T)
		if err := jsonx.Unmarshal(row, item, len(row), jsontext.AllowInvalidUTF8(true)); err != nil {
			return nil, unusable(r, brokenItem)
		}
		return item, nil
	}
	return nil, unusable(r, otherItem)
}

type metadata[T any] struct {
	Rows []T `json:"Metadata"`
}

// read is a GET of what Plex puts in the MediaContainer envelope. A Plex server
// sends the envelope whatever it holds, so an answer without one is no answer
// of Plex and never an empty list.
func read[T any](ctx context.Context, c *Client, r rest.Request) (*T, error) {
	var answer struct {
		MediaContainer *T `json:"MediaContainer"`
	}
	if err := c.server.Do(ctx, r, &answer); err != nil {
		return nil, routeError(r, err)
	}
	if answer.MediaContainer == nil {
		return nil, unusable(r, noEnvelope)
	}
	return answer.MediaContainer, nil
}

// put sends a change, once. Plex says nothing in its answer, and a page is
// another program's, such as a proxy that wants a sign-in.
func (c *Client) put(ctx context.Context, r rest.Request) error {
	r.Method = http.MethodPut
	var said []byte
	if err := c.server.Do(ctx, r, &said); err != nil {
		return err
	}
	if start := strings.ToLower(string(said[:min(len(said), 64)])); strings.Contains(start, "<html") || strings.Contains(start, "<!doctype") {
		return unusable(r, page)
	}
	return nil
}

// at puts the request in front of err as rest does.
func at(r rest.Request, err error) error {
	return fmt.Errorf("%s %s: %w", cmp.Or(r.Method, http.MethodGet), r.Route, err)
}
