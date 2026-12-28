package plexapi

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/xmlx"
)

// plexTVBase is the plex.tv API origin. Tests override this per instance
// via WithTVBaseURL.
const plexTVBase = "https://plex.tv"

// sharedServersRoute is the shared_servers endpoint's route, which is what its
// errors name. The machine identifier reaches the request path and never an
// error: no rule bounds its shape, so it can carry a credential into a
// consumer's logs, and the caller holds the value it passed.
const sharedServersRoute = "/api/servers/{machineIdentifier}/shared_servers"

// SharedServer is one <SharedServer> element from the plex.tv
// shared_servers endpoint: a user the server is shared with, and the
// user-scoped access token for it, ready for [Client.ForToken].
type SharedServer struct {
	AccessToken masked.Secret
	UserID      string
	Username    string
}

// sharedServersXML is the response envelope for shared_servers.
type sharedServersXML struct {
	XMLName      xml.Name `xml:"MediaContainer"`
	SharedServer []struct {
		UserID      string `xml:"userID,attr"`
		Username    string `xml:"username,attr"`
		AccessToken string `xml:"accessToken,attr"`
	} `xml:"SharedServer"`
}

// sharedServersLimits bounds the shared_servers document before encoding/xml
// tokenizes it. The shape is fixed and tiny: one MediaContainer holding a flat
// list of attribute-only SharedServer elements, so every bound sits far above
// the real contract while still rejecting the amplification a wire-only byte
// cap admits.
var sharedServersLimits = xmlx.Limits{
	MaxTextRunBytes: 8 << 10,
	MaxTokenBytes:   16 << 10,
	MaxTagAttrs:     32,
	MaxDepth:        8,
	MaxElements:     50_000,
}

// TV is a client for the plex.tv account API (as opposed to a local Plex
// Media Server). Its built-in client verifies TLS against the OS trust store
// and never follows redirects, so the admin token cannot be forwarded off
// plex.tv by a compromised redirect or CDN front; [WithTVHTTPClient]
// replaces that client, and its copy follows none either.
type TV struct {
	token      masked.Secret
	httpClient *http.Client
	proxy      func(*http.Request) (*url.URL, error)
	base       string
	timeout    time.Duration // of the client, as Client.ownTimeout
}

// TVOption configures NewTV.
type TVOption func(*TV)

// WithTVHTTPClient replaces the built-in hardened client (tests).
func WithTVHTTPClient(hc *http.Client) TVOption {
	return func(t *TV) { t.httpClient = hc }
}

// WithTVProxy sets the proxy the built-in client asks before each request: a
// nil URL dials direct. Without it, or with a nil fn, it dials plex.tv direct,
// whatever the process environment holds. fn is asked with a copy of the
// request without the credentials WithProxy lists. NewTV refuses a non-nil
// fn beside WithTVHTTPClient, whose client brings its own transport.
func WithTVProxy(fn func(*http.Request) (*url.URL, error)) TVOption {
	return func(t *TV) { t.proxy = fn }
}

// WithTVBaseURL replaces the plex.tv origin by one on this machine, such as
// http://127.0.0.1:8080 (tests). NewTV refuses any other, since the administrator's token
// goes there.
func WithTVBaseURL(base string) TVOption {
	return func(t *TV) { t.base = base }
}

// NewTV returns a plex.tv client authenticated with the given token. It
// returns an *InputError, which matches [ErrConfig], for a token that cannot work, an
// address WithTVBaseURL does not take and WithTVProxy beside WithTVHTTPClient.
func NewTV(token masked.Secret, opts ...TVOption) (*TV, error) {
	t := &TV{token: token, base: plexTVBase}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	if !usable(token) {
		return nil, refuseSetup(emptyOrSpaced)
	}
	base, err := httpclient.ParseBaseURL(t.base, httpclient.AllowPlaintext(true))
	if err != nil {
		return nil, refuseSetup("invalid address in place of plex.tv: %w", err)
	}
	if t.base = base.String(); t.base != plexTVBase && !isLoopback(base.Hostname()) {
		return nil, refuseSetup("invalid address in place of plex.tv: it must be this machine's own, such as http://127.0.0.1:8080")
	}
	if t.httpClient != nil {
		if t.proxy != nil {
			return nil, refuseSetup("WithTVProxy cannot be combined with WithTVHTTPClient, whose client brings its own transport")
		}
		hc := *t.httpClient
		hc.Transport, hc.CheckRedirect = httpclient.WitnessSend(cmp.Or(hc.Transport, http.DefaultTransport)), httpclient.RefuseAllRedirects
		t.timeout, hc.Timeout = hc.Timeout, 0
		t.httpClient = &hc
		return t, nil
	}
	own, err := httpclient.CredentialTransport(httpclient.CredentialConfig{Proxy: redactedProxy(t.proxy)})
	if err != nil {
		return nil, err
	}
	t.timeout = 30 * time.Second
	t.httpClient = &http.Client{Transport: httpclient.WitnessSend(own), CheckRedirect: httpclient.RefuseAllRedirects}
	return t, nil
}

// SharedServers returns the users the identified server is shared with,
// including their user-scoped access tokens. An empty response body (which
// plex.tv sometimes returns instead of an empty <MediaContainer/>) yields
// zero servers, not a parse error.
func (t *TV) SharedServers(ctx context.Context, machineIdentifier string) ([]SharedServer, error) {
	within, stop := atMost(ctx, t.timeout)
	defer stop()
	servers, err := t.sharedServers(within, machineIdentifier)
	return servers, judge(ctx, within, err)
}

func (t *TV) sharedServers(ctx context.Context, machineIdentifier string) ([]SharedServer, error) {
	apiPath := "/api/servers/" + url.PathEscape(machineIdentifier) + "/shared_servers"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.base+apiPath, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("plexapi: plex.tv shared_servers: building request: %w", httpclient.LogSafeError(err))
	}
	req.Header.Set("Accept", "application/xml")
	req.Header.Set("X-Plex-Token", t.token.Reveal())

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return nil, fail(unanswered(http.MethodGet, err), "plex.tv shared_servers: %w", httpclient.LogSafeError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		httpclient.DrainClose(resp.Body)
		return nil, &StatusError{Method: http.MethodGet, Path: sharedServersRoute, Code: resp.StatusCode}
	}
	body, err := httpclient.ReadLimitedBody(resp.Body, DefaultMaxBodyBytes)
	if err != nil {
		if _, ok := errors.AsType[*httpclient.ResponseTooLargeError](err); ok {
			return nil, &ResponseTooLargeError{
				Method: http.MethodGet, Path: sharedServersRoute, Limit: DefaultMaxBodyBytes,
			}
		}
		return nil, fail(unanswered(http.MethodGet, err), "plex.tv shared_servers: reading body: %w", httpclient.LogSafeError(err))
	}
	if len(body) == 0 {
		return nil, nil
	}
	if err := xmlx.Preflight(body, sharedServersLimits); err != nil {
		return nil, badAnswer("plex.tv shared_servers: %w", err)
	}
	var result sharedServersXML
	if err := xml.Unmarshal(body, &result); err != nil {
		return nil, &sharedServersXMLError{cause: err}
	}
	var out []SharedServer
	for _, s := range result.SharedServer {
		out = append(out, SharedServer{AccessToken: masked.NewSecret(s.AccessToken), UserID: s.UserID, Username: s.Username})
	}
	return out, nil
}

// sharedServersXMLError reports a shared_servers answer encoding/xml refused.
// It renders the route, whether the document was malformed or of another
// shape, and a malformed document's line, never the parse error's text: that
// quotes element names, entities and attribute values the answer wrote, which
// can carry a credential into a consumer's logs. errors.Is still reaches the
// parse error through Is, while no Unwrap hands its text to a caller.
type sharedServersXMLError struct {
	cause error
}

func (e *sharedServersXMLError) Error() string {
	if se, ok := errors.AsType[*xml.SyntaxError](e.cause); ok {
		return fmt.Sprintf("plexapi: plex.tv %s %s: parsing XML: malformed document at line %d",
			http.MethodGet, sharedServersRoute, se.Line)
	}
	return fmt.Sprintf("plexapi: plex.tv %s %s: parsing XML: the document is not a shared_servers answer",
		http.MethodGet, sharedServersRoute)
}

// GoString keeps %#v to the message, which would otherwise print the cause.
func (e *sharedServersXMLError) GoString() string { return e.Error() }

func (e *sharedServersXMLError) Is(target error) bool {
	return errors.Is(e.cause, target)
}
