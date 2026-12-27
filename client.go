package plexapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
	"golang.org/x/net/idna"
)

// DefaultMaxBodyBytes caps metadata, session, history, and server-info
// responses (10 MB).
const DefaultMaxBodyBytes = 10 << 20

// DefaultMaxListBodyBytes caps full section listings (40 MB).
const DefaultMaxListBodyBytes = 40 << 20

// DefaultMaxListRows caps the rows one paged listing read may go on
// accumulating with a further request still to go out: such a read ends on
// *IncompleteReadError rather than reading an origin's count out. An answer
// that delivered its listing whole is handed over instead, and what one
// answer may hold is the read cap its own path carries, [WithMaxListBodyBytes]
// bounding an answer rather than a row. The cap is 45 times the largest
// captured section (4461 items, a row measuring 2.7 KB on average;
// testdata/README.md). [WithMaxListRows] raises it.
const DefaultMaxListRows = 200_000

// Transport/retry defaults. Attempt counts are total (3 = first try + 2
// retries). The response-header timeout is per attempt and lives on the
// transport, so a whole retry sequence is not capped by it.
const (
	defaultMaxAttempts      = 3
	defaultBaseDelay        = 200 * time.Millisecond
	defaultRequestTimeout   = 2 * time.Minute
	perAttemptHeaderTimeout = 15 * time.Second
)

// Client is a Plex Media Server API client for one base URL + token.
// A single Client is safe for concurrent use. Construct with New.
type Client struct {
	httpClient    *http.Client
	baseTransport *http.Transport
	logger        *slog.Logger
	baseURL       *url.URL
	basePath      *url.URL
	token         masked.Secret
	timeout       time.Duration
	maxBody       int64
	maxListBody   int64
	maxListRows   int64
}

// Option configures New.
type Option func(*options)

type options struct {
	httpClient  *http.Client
	logger      *slog.Logger
	observer    httpclient.Observer
	proxy       func(*http.Request) (*url.URL, error)
	caPEM       []byte
	timeout     time.Duration
	attempts    int
	baseDelay   time.Duration
	maxBody     int64
	maxListBody int64
	maxListRows int64
	caSet       bool
}

// WithHTTPClient supplies a caller-owned *http.Client in place of the
// built-in stack, so no retries, CA pin or redirect policy are installed.
// New copies hc's fields, sharing its Jar and Transport, and wraps that
// Transport (http.DefaultTransport when nil, read at each call) so each call
// to it first runs the [Paced] wait its request's context carries. hc is
// never changed, and later changes to its fields do not reach the Client.
// New refuses it beside WithCACertPEM or a non-nil WithProxy.
func WithHTTPClient(hc *http.Client) Option {
	return func(o *options) { o.httpClient = hc }
}

// WithProxy sets the proxy the built-in transport asks before each request,
// the CA-pinned one included: a nil URL dials direct. Without it, or with a
// nil fn, every request dials direct, whatever the process environment holds.
// fn is asked with a copy of the request without the X-Plex-Token header, the
// URL userinfo, the Authorization header and the query; the path is kept as
// written. httpclient.ProxyFunc builds fn from an app's proxy settings. New
// refuses a non-nil fn beside WithHTTPClient, whose client brings its own
// transport.
func WithProxy(fn func(*http.Request) (*url.URL, error)) Option {
	return func(o *options) { o.proxy = fn }
}

// WithCACertPEM pins the CA(s) in pem as the sole TLS trust anchors, for a
// Plex behind a self-signed or private CA. The caller owns reading the PEM
// (the library does no file I/O): httpclient.ReadCAFile(setting, path) reads a
// CA file with errors that name the setting and never the path. An empty pem,
// or pinning beside WithHTTPClient, is an error at construction.
func WithCACertPEM(pem []byte) Option {
	return func(o *options) { o.caPEM, o.caSet = pem, true }
}

// WithMaxAttempts sets the built-in retry loop's TOTAL number of attempts per
// GET including the first (default 3, minimum 1; 1 disables retries). The
// loop never retries a write.
func WithMaxAttempts(n int) Option {
	return func(o *options) { o.attempts = n }
}

// WithBaseDelay sets the built-in retry loop's initial backoff (default 200ms).
func WithBaseDelay(d time.Duration) Option {
	return func(o *options) { o.baseDelay = d }
}

// WithTimeout sets the per-request ceiling applied ONLY when the caller's
// context has no deadline (default 2m). It counts every [Paced] wait. A call it
// ends is worth trying again, as httpclient.IsTransient says of its error, except a
// track change.
func WithTimeout(d time.Duration) Option {
	return func(o *options) { o.timeout = d }
}

// WithObserver reports each request on the built-in transport to o as
// httpclient's retry loop reports it: one httpclient.Attempt per try, an
// attempt that ended in its [Paced] wait included, then one
// httpclient.Outcome. No record holds the request or its URL; a nil func and
// the zero Observer report nothing. WithHTTPClient's client reports nothing.
func WithObserver(o httpclient.Observer) Option {
	return func(opt *options) { opt.observer = o }
}

// WithLogger sets the slog.Logger for the client's own diagnostics (the
// construction-time plaintext-URL warning and the over-cap response
// warning). Defaults to slog.Default().
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l != nil {
			o.logger = l
		}
	}
}

// WithMaxBodyBytes sets the read cap for metadata, session, history, and
// server-info responses (default DefaultMaxBodyBytes). Non-positive values
// are ignored.
func WithMaxBodyBytes(n int64) Option {
	return func(o *options) {
		if n > 0 {
			o.maxBody = n
		}
	}
}

// WithMaxListBodyBytes sets the read cap for full section listings
// (default DefaultMaxListBodyBytes). Non-positive values are ignored.
func WithMaxListBodyBytes(n int64) Option {
	return func(o *options) {
		if n > 0 {
			o.maxListBody = n
		}
	}
}

// WithMaxListRows sets the row cap one paged listing read may hold with a
// further request still to go out: such a read ends on *IncompleteReadError
// (default DefaultMaxListRows). An answer that delivered its listing whole is
// handed over under the body cap [WithMaxListBodyBytes] sets instead. Every
// paged listing read is held to it, [Client.SectionItems],
// [Client.WalkSectionItems], [Client.WalkHistory] and [Client.UpdatedSince].
// Non-positive values are ignored.
func WithMaxListRows(n int64) Option {
	return func(o *options) {
		if n > 0 {
			o.maxListRows = n
		}
	}
}

// New validates baseURL (an http or https URL with a host) and returns a
// Client. Without WithHTTPClient, the built-in transport trusts the OS store
// or WithCACertPEM's CA, dials direct unless WithProxy names a proxy, sets a
// response-header timeout on each attempt, retries as httpclient's retry round
// tripper does and refuses every redirect. A path on baseURL, such as a reverse
// proxy's sub-path, prefixes every request; a trailing slash changes nothing.
// It warns when baseURL is plain http to a non-local host. token is revealed
// only into the X-Plex-Token header. A refused argument is an [InputError] that matches
// [ErrConfig].
func New(baseURL string, token masked.Secret, opts ...Option) (*Client, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, refuseSetup("invalid Plex server URL: it does not parse as a URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, refuseSetup("invalid Plex server URL: it must use the http or https scheme")
	}
	if parsed.Hostname() == "" {
		return nil, refuseSetup("invalid Plex server URL: it must include a host")
	}

	o := options{
		timeout:     defaultRequestTimeout,
		attempts:    defaultMaxAttempts,
		baseDelay:   defaultBaseDelay,
		maxBody:     DefaultMaxBodyBytes,
		maxListBody: DefaultMaxListBodyBytes,
		maxListRows: DefaultMaxListRows,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	hc := o.httpClient
	if hc != nil && o.caSet {
		return nil, refuseSetup("WithCACertPEM cannot be combined with WithHTTPClient, whose client brings its own transport")
	}
	if hc != nil && o.proxy != nil {
		return nil, refuseSetup("WithProxy cannot be combined with WithHTTPClient, whose client brings its own transport")
	}
	var base *http.Transport
	if hc == nil {
		hc, base, err = newHTTPClient(&o)
		if err != nil {
			return nil, err
		}
	} else {
		hc = pacedCopy(hc)
	}
	warnIfPlaintextURL(cmp.Or(o.logger, slog.Default()), parsed)
	return &Client{
		baseURL:       parsed,
		basePath:      basePath(parsed),
		token:         token,
		httpClient:    hc,
		baseTransport: base,
		logger:        o.logger,
		timeout:       o.timeout,
		maxBody:       o.maxBody,
		maxListBody:   o.maxListBody,
		maxListRows:   o.maxListRows,
	}, nil
}

// ForToken returns a Client for the same server and transport but a
// different token — the per-user client for stream selection (see
// SetAudioStream).
func (c *Client) ForToken(token masked.Secret) *Client {
	clone := *c
	clone.token = token
	return &clone
}

// BaseURL returns a deep copy of the configured server base URL (for
// deriving a websocket URL or logging the host). Mutating it never
// re-targets the client. Join a route under its path with
// [url.URL.JoinPath]: resolving an absolute route against it drops the prefix.
func (c *Client) BaseURL() *url.URL {
	return c.baseURL.Clone()
}

// Token returns the client's token, for comparing tokens with
// [masked.Secret.Equal], constructing the plex.tv client ([NewTV]) with the
// same credential, and revealing it into the X-Plex-Token header of a
// caller-owned protocol upgrade (a websocket dial). Never place its revealed
// text in a URL.
func (c *Client) Token() masked.Secret { return c.token }

// RedirectPolicy returns the client's redirect policy (its CheckRedirect
// function) so a caller-owned protocol upgrade — a websocket dialer — can
// enforce the same policy on its own http.Client. Nil when the client was
// built via WithHTTPClient without a CheckRedirect.
func (c *Client) RedirectPolicy() func(req *http.Request, via []*http.Request) error {
	return c.httpClient.CheckRedirect
}

// BaseTransport returns a clone of the hardened base transport: the client's
// CA trust, proxy and per-attempt header timeout, without the retry
// round-tripper or the [Paced] wait, for a caller-owned protocol upgrade (a
// WebSocket dialer). Its fields, root pool and protocol list are copies, so
// changing them never affects the client. Its function fields stay the
// client's: the proxy, the dialer and the CONNECT hooks, whose
// GetProxyConnectHeader reads the client's ProxyConnectHeader. Nil under
// WithHTTPClient.
func (c *Client) BaseTransport() *http.Transport {
	if c.baseTransport == nil {
		return nil
	}
	t := c.baseTransport.Clone()
	if cfg := t.TLSClientConfig; cfg != nil {
		if cfg.RootCAs != nil {
			cfg.RootCAs = cfg.RootCAs.Clone()
		}
		cfg.NextProtos = slices.Clone(cfg.NextProtos)
	}
	return t
}

// bodyStallTimeout gives up an answer whose body stops coming in the middle: the longest
// one read of it may wait. net/http unpacks gzip 32 KB at a time, so it accepts about
// 1 KB a second. A variable so a test can shorten it.
var bodyStallTimeout = 30 * time.Second

// newHTTPClient puts the pacer under the retry round-tripper, so each retry
// waits as the first attempt does.
func newHTTPClient(o *options) (*http.Client, *http.Transport, error) {
	var base *http.Transport
	if o.caSet {
		tr, err := httpclient.CATransport(o.caPEM, httpclient.WithProxy(redactedProxy(o.proxy)))
		if err != nil {
			return nil, nil, refuseSetup("pinning Plex CA: %w", err)
		}
		base = tr
	} else {
		base = httpclient.Transport(httpclient.WithProxy(redactedProxy(o.proxy)))
	}
	base.ResponseHeaderTimeout = perAttemptHeaderTimeout

	// 0 reaches the round-tripper as "unset, take the default 3", so
	// WithMaxAttempts's "1 disables retries" has to map to -1, not to 0.
	attempts := o.attempts
	if attempts < 1 {
		attempts = -1
	}

	return httpclient.NewRetry(pacedTransport{next: httpclient.StallTimeout(base, bodyStallTimeout)}, httpclient.RefuseAllRedirects, httpclient.TransportConfig{
		MaxAttempts: attempts,
		BaseDelay:   o.baseDelay,
		Observer:    o.observer,
	}), base, nil
}

func pacedCopy(hc *http.Client) *http.Client {
	c := *hc
	c.Transport = pacedTransport{next: c.Transport}
	return &c
}

// redactedRequest returns a clone of req without the credentials a Plex
// request can hold: the X-Plex-Token header, the URL's userinfo and the
// Authorization header http.Client builds from it, and the query, where Plex
// also accepts the token and a caller-built path can put it.
func redactedRequest(req *http.Request) *http.Request {
	r := req.Clone(req.Context())
	r.Header.Del("X-Plex-Token")
	r.Header.Del("Authorization")
	r.URL.User = nil
	r.URL.RawQuery = ""
	return r
}

// redactedProxy wraps fn so it is asked with redactedRequest's copy: net/http
// hands Transport.Proxy the request as sent.
func redactedProxy(fn func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	if fn == nil {
		return nil
	}
	return func(req *http.Request) (*url.URL, error) { return fn(redactedRequest(req)) }
}

// warnIfPlaintextURL emits one construction-time warning when the server
// URL is http:// to a non-loopback, non-docker-short-name host. A dotless
// hostname is treated as a docker network name and stays quiet.
func warnIfPlaintextURL(logger *slog.Logger, u *url.URL) {
	if u == nil || u.Scheme != "http" {
		return
	}
	host := u.Hostname()
	// net/http dials the ASCII form (idnaASCII). Its copy of idna converts a few names this one refuses, so their full stops count below.
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	if host == "" || host == "localhost" {
		return
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLoopback() {
			return
		}
	} else if !strings.ContainsAny(host, ".\u3002\uFF0E\uFF61") {
		return
	}
	logger.Warn("plex server URL is http:// to a non-local host; X-Plex-Token will transit unencrypted. " +
		"Front Plex with a TLS proxy and use https:// for off-LAN deployments.")
}

// basePath is base's path with dot segments removed and escapes kept, minus
// a trailing slash, so each route appends to it verbatim. The slash is cut
// from the escaped form, where an escaped %2F ending a segment stays.
func basePath(base *url.URL) *url.URL {
	cleaned := base.JoinPath()
	escaped := cleaned.EscapedPath()
	if trimmed, ok := strings.CutSuffix(escaped, "/"); ok {
		return &url.URL{Path: strings.TrimSuffix(cleaned.Path, "/"), RawPath: trimmed}
	}
	return &url.URL{Path: cleaned.Path, RawPath: escaped}
}

// serverRoute resolves ref against the server root: dot segments go, escapes
// stay, and no spelling climbs above the root, so a route appended to the
// base path stays under it.
func serverRoute(ref *url.URL) *url.URL {
	return (&url.URL{Path: "/"}).ResolveReference(ref)
}

// resolvePath validates that path is server-relative and appends its route
// under the base URL's path. Resolving against the base URL itself would
// replace that path with an absolute route (RFC 3986 section 5.2.2), sending
// the token to whatever answers at the host's root. An absolute or
// scheme-relative reference would name another origin and leak the token to it.
func (c *Client) resolvePath(method, path string) (string, error) {
	ref, err := url.Parse(path)
	if err != nil {
		return "", refuse("%s: the request path does not parse as a URL reference", method)
	}
	if ref.IsAbs() || ref.Host != "" {
		return "", refuse("%s: the request path must be relative to the configured server", method)
	}
	route := serverRoute(ref)
	target := url.URL{
		Scheme:   c.baseURL.Scheme,
		User:     c.baseURL.User,
		Host:     c.baseURL.Host,
		Path:     c.basePath.Path + route.Path,
		RawPath:  c.basePath.EscapedPath() + route.EscapedPath(),
		RawQuery: ref.RawQuery,
	}
	return target.String(), nil
}

// requestRoute returns a request path's route: its path component, carrying no
// query string, no fragment and no authority. Plex accepts X-Plex-Token as a
// query parameter and a caller builds its own path ([RawPath], [Client.Get]),
// so whatever a request target holds can hold the credential, and no error
// message or log line in this package renders more than the route. A path that
// does not parse has no route; resolvePath refuses it before anything is sent.
func requestRoute(path string) string {
	ref, err := url.Parse(path)
	if err != nil {
		return ""
	}
	return ref.EscapedPath()
}

// plexProtocolHeader is the header Plex Media Server sets on every answer it
// writes, 404s included, direct and behind Caddy
// (testdata/answers/answer-proxy-route-missing.json; net/http canonicalises
// the name HTTP/2 lowercased).
const plexProtocolHeader = "X-Plex-Protocol"

// callKind says what a request addressed, which decides what its 404 may mean
// and whether that error names a subject. callByObject names an object: a path
// a key-validating builder produced, or a stream write's media part. callRoute
// is stamped by each builder whose path names no object and by Client.Get.
// callUnclassified is the zero value, so a descriptor nothing classified falls
// to the unknown answer, the only class that can neither lose data nor claim a
// feature is unserved, and names no subject. No 404 of any kind reports an
// object absent.
type callKind int

const (
	callUnclassified callKind = iota
	callRoute
	callByObject
)

// notFoundError classifies a 404 for the call that got it. The marker is the
// header's first value, read for being nonempty and never for what it says. A
// 404 without it is a config-fault *StatusError, whether another server wrote
// it or an intermediary stripped or blanked Plex's; one an intermediary marks
// (answer-proxy-added-marker) takes its call's class. Only a stamped route
// call reports an unserved route: everything else falls to the unknown answer
// rather than to the class a degradation arm swallows.
func notFoundError(kind callKind, method, route string, h http.Header) error {
	if h.Get(plexProtocolHeader) == "" {
		return &StatusError{Method: method, Path: route, Code: http.StatusNotFound}
	}
	if kind == callRoute {
		return fmt.Errorf("plexapi: %s %s: %w", method, route, ErrRouteNotServed)
	}
	return &UnknownAnswerError{
		Method:      method,
		Path:        route,
		Code:        http.StatusNotFound,
		namedObject: kind == callByObject,
	}
}

// readEnvelope issues one enveloped read and refuses an answer that carried no
// MediaContainer at all. Its target is *MC[T], so the compiler guarantees the
// answer was meant to be enveloped and nothing has to infer it from the result:
// mcEnvelope holds the envelope behind a pointer, which stays nil for an empty
// body, null, {} or a null container, and out is written only once one arrived.
// Another JSON value, such as [], is refused by the decoder and is the same answer.
func readEnvelope[T any](ctx context.Context, c *Client, method, path string, kind callKind, maxBytes int64, out *MC[T]) error {
	var answer mcEnvelope[T]
	if err := c.do(ctx, method, path, kind, maxBytes, &answer); err != nil {
		if refused, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && answer.MediaContainer == nil {
			return envelopelessAnswer(method, requestRoute(path), refused)
		}
		return err
	}
	if answer.MediaContainer == nil {
		return envelopelessAnswer(method, requestRoute(path), nil)
	}
	out.MediaContainer = *answer.MediaContainer
	return nil
}

// fetchPath reads a general-cap descriptor and fetchList a list-cap one. The
// two are the only places a descriptor's read cap is chosen, so the rule that a
// Path decodes under WithMaxBodyBytes and a ListPath under
// WithMaxListBodyBytes (docs/how-it-works.md, "Read caps") is applied once
// rather than at each call site. They are also the one place a path addressing
// nothing is refused, because only a row-returning read can decode the root's
// answer as rows.
func fetchPath[T any](ctx context.Context, c *Client, path Path, out *MC[T]) error {
	if err := refuseRowlessRoot(http.MethodGet, path.path); err != nil {
		return err
	}
	return readEnvelope(ctx, c, http.MethodGet, path.path, path.kind, c.maxBody, out)
}

func fetchList[T any](ctx context.Context, c *Client, path ListPath, out *MC[T]) error {
	if err := refuseRowlessRoot(http.MethodGet, path.path); err != nil {
		return err
	}
	return readEnvelope(ctx, c, http.MethodGet, path.path, path.kind, c.maxListBody, out)
}

// refuseRowlessRoot refuses a row-returning fetcher's path that addresses
// nothing: the empty path a zero descriptor carries, and any spelling that
// resolves to the server root, whose 200 holds no rows and would decode as
// zero rows with a nil error. The test is the resolved route rather than the
// spelling: "/", ".", "./" and the relative forms that climb past the root all
// reach it while none of them is empty. Client.Get is not
// guarded this way, because Client.Identity reads the root through GetInto.
func refuseRowlessRoot(method, path string) error {
	if path == "" {
		return errEmptyPath(method)
	}
	ref, err := url.Parse(path)
	if err != nil {
		return nil // the caller's path is refused where it is resolved.
	}
	if serverRoute(ref).EscapedPath() != "/" {
		return nil
	}
	return refuse("%s %s: request path addresses nothing; it resolves to the server root, "+
		"whose answer holds no rows, so nothing was sent: build the path with a path builder or "+
		"RawPath, and read the root through Client.Identity", method, requestRoute(path))
}

func errEmptyPath(method string) error {
	return refuse("%s: empty request path; a zero Path or ListPath addresses nothing, "+
		"so nothing was sent: build the path with a path builder or RawPath", method)
}

// transportError keeps errNoTransport whole, since its text is this package's
// own and names no request. It reads the proxy's reason before CauseOf, so an
// error holding the proxy's failed lookup reads as the proxy's, whatever else
// it joins and whichever cause CauseOf ranks first (a TLS failure ranks above
// DNS).
func transportError(err error) error {
	//nolint:errorlint // Do's own *url.Error; a chain walk runs foreign Is methods
	if ue, ok := err.(*url.Error); ok && ue.Err == errNoTransport {
		return errNoTransport
	}
	reduced := httpclient.LogSafeError(err)
	if pce, ok := httpclient.ProxyConnectErrorOf(err); ok && pce.ProxyConnectReason() == httpclient.ProxyLookupFailed {
		return fmt.Errorf("the proxy name did not resolve: %w", reduced)
	}
	if httpclient.CauseOf(err) != httpclient.CauseDNS {
		return reduced
	}
	return fmt.Errorf("a name did not resolve: %w", reduced)
}

// do is send under WithTimeout's ceiling, and says whether the error is worth another
// try: nothing is once the caller's time is over, and a call that only the ceiling ended
// is.
func (c *Client) do(ctx context.Context, method, path string, kind callKind, maxBytes int64, result any) error {
	within, cancel := httpclient.ContextWithDefaultTimeout(ctx, c.timeout)
	defer cancel()
	err := c.send(within, method, path, kind, maxBytes, result)
	switch {
	case err == nil:
		return nil
	case !live(ctx):
		return httpclient.Permanent(err)
	case !live(within) && errors.Is(err, context.DeadlineExceeded):
		return &kindError{error: err, cause: httpclient.AttemptTimeout(err), kind: KindOf(err)}
	}
	return err
}

// send issues one authenticated request and decodes the JSON body into result
// (skipped when result is nil or the body is empty). A 404 is classified by
// notFoundError against the call kind, other non-200s map to *StatusError, and
// an over-cap body to *ResponseTooLargeError. It judges no decoded answer's
// shape: the envelope refusal lives in readEnvelope, whose target the compiler
// guarantees is an envelope. An empty path is refused before anything is sent,
// and refuseRowlessRoot owns the wider refusal.
func (c *Client) send(ctx context.Context, method, path string, kind callKind, maxBytes int64, result any) error {
	if path == "" {
		return errEmptyPath(method)
	}
	target, err := c.resolvePath(method, path)
	if err != nil {
		return err
	}
	route := requestRoute(path)
	req, err := http.NewRequestWithContext(ctx, method, target, http.NoBody)
	if err != nil {
		return fmt.Errorf("plexapi: %s %s: building request: %w", method, route, httpclient.LogSafeError(err))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", c.token.Reveal())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		err = ownError(ctx, err)
		return fail(unanswered(method, err), "%s %s: %w", method, route, transportError(err))
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		httpclient.DrainClose(resp.Body)
		return notFoundError(kind, method, route, resp.Header)
	case resp.StatusCode != http.StatusOK:
		httpclient.DrainClose(resp.Body)
		return &StatusError{Method: method, Path: route, Code: resp.StatusCode}
	}

	if result == nil {
		err := refuseForeign(method, route, resp)
		httpclient.DrainClose(resp.Body)
		return err
	}
	return c.decodeBody(ctx, method, route, resp.Body, maxBytes, result)
}

// live is false once ctx has ended, and for a deadline already past before its
// timer fires.
func live(ctx context.Context) bool {
	if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
		return false
	}
	return ctx.Err() == nil
}

// refuseForeign refuses a write's 200 that Plex did not mark, unless its body is
// empty: Plex answers a write that worked with no content (testdata/README.md). A
// body that fails before its first byte is not known to be empty.
func refuseForeign(method, route string, resp *http.Response) error {
	if isSafeMethod(method) || resp.Header.Get(plexProtocolHeader) != "" {
		return nil
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1))
	switch {
	case n > 0:
		return &UnknownAnswerError{Method: method, Path: route, Code: http.StatusOK, flaw: answerForeign}
	case err != nil:
		return fail(KindOutcomeUnknown, "%s %s: reading body: %w", method, route, httpclient.LogSafeError(err))
	}
	return nil
}

// decodeBody stream-decodes a capped JSON body into result. The cap outranks
// everything, as *ResponseTooLargeError; then data after a whole value; then
// a failed read, since the body ends only on io.EOF itself and any other read
// error is a transfer that failed, whatever the decoder made of the bytes;
// then the decoder. An empty body decodes to nothing, since some Plex
// endpoints answer 200 with no payload.
func (c *Client) decodeBody(ctx context.Context, method, route string, body io.Reader, maxBytes int64, result any) error {
	// The probe reads one byte past the cap to detect an over-cap body. At the
	// int64 maximum maxBytes+1 would wrap negative, which reads as no bytes.
	limit := maxBytes
	if limit < math.MaxInt64 {
		limit++
	}
	cr := &countingReader{r: io.LimitReader(body, limit)}
	dec := json.NewDecoder(cr)
	decErr := dec.Decode(result)
	// Whether the answer carried anything after the first value is a question
	// about bytes, not about what they parse as: encoding/json synthesises
	// io.ErrUnexpectedEOF both for a trailing scalar cut mid-token and for a
	// transfer cut after the value. The probe reads the decoder's buffer before
	// the raw remainder, since the drain below bypasses that buffer. A nonzero
	// offset is a whole value read, which the target may still have refused.
	extra := (decErr == nil || dec.InputOffset() > 0) && firstNonSpaceByte(io.MultiReader(dec.Buffered(), cr))
	// The drain measures the body against the cap without holding it, and the
	// read error is taken after it, so a failure it meets counts too.
	_, _ = io.Copy(io.Discard, cr)
	readErr := cr.err
	if readErr != nil {
		readErr = ownError(ctx, readErr)
	}
	if cr.n > maxBytes {
		cmp.Or(c.logger, slog.Default()).Warn("plexapi: response exceeded read cap",
			"method", method, "route", route, "cap_bytes", maxBytes)
		return &ResponseTooLargeError{Method: method, Path: route, Limit: maxBytes}
	}
	switch {
	// A byte after the value is data, whether or not it parses as one.
	case extra:
		return trailingDataAnswer(method, route)
	// io.ErrUnexpectedEOF itself is a transfer cut short of its promised
	// length, so it stays a decode error unwrapping to its io sentinel, from
	// the reader as from the decoder below. Identity, not a chain match: an
	// error wrapping it carries text this package did not write.
	case readErr == io.ErrUnexpectedEOF:
		return fail(unanswered(method, readErr), "%s %s: decoding response: %w", method, route, readErr)
	// Any other read error is the transfer failing, and reducing its text is
	// the HTTP client's job.
	case readErr != nil:
		return fail(unanswered(method, readErr), "%s %s: reading body: %w", method, route, httpclient.LogSafeError(readErr))
	case decErr == nil:
		return nil // the value is the whole body
	// The decoder's offset moves only once it has read a whole value, so an
	// error after that is the target's refusal, even a field type's bare
	// io.EOF or io.ErrUnexpectedEOF; before it, those two are the framing's.
	case dec.InputOffset() > 0:
		return decodeFailure(method, route, decErr, result)
	case decErr == io.EOF && cr.n == 0:
		return nil // empty body
	// io.EOF on a non-empty body is a complete answer that starts no JSON
	// value, a body of whitespace alone, so it answers as the other unusable
	// 200s do.
	case decErr == io.EOF:
		return valuelessAnswer(method, route)
	case decErr == io.ErrUnexpectedEOF:
		return badAnswer("%s %s: decoding response: %w", method, route, decErr)
	// No whole value was read, so a syntax error here is the body's own and
	// not one a field's type returned.
	default:
		return notJSON(method, route, cr.first, decodeFailure(method, route, decErr, result))
	}
}

// notJSON is err for a body whose JSON breaks, first its first byte: an unknown answer
// when it does not start as a JSON object, as every answer of Plex does. One that does
// and breaks later can be a damaged answer of Plex.
func notJSON(method, route string, first byte, err error) error {
	cause, ok := errors.AsType[*json.SyntaxError](err)
	switch {
	case !ok:
		return err
	case first == '{':
		return badAnswer("%s %s: decoding response: %w, so the answer is not JSON: "+
			"check the base URL and any proxy in front of Plex", method, route, cause)
	}
	return &UnknownAnswerError{Method: method, Path: route, Code: http.StatusOK, flaw: answerNotJSON, cause: cause}
}

// decodeFailure reports a JSON answer the decoder refused, decoded into
// target. It renders a cause only where every byte of the rendering is one
// this package can establish as its own. A *json.SyntaxError quotes one byte
// of the answer, which cannot carry a credential, and renders with no Offset,
// since a decoder's byte position and an integer a field type took from the
// answer are both int64. A *json.InvalidUnmarshalError renders only where its
// type is the value handed to the decoder, the caller's own mistake it reports.
func decodeFailure(method, route string, err error, target any) error {
	switch e := err.(type) {
	case *json.SyntaxError:
		safe := *e
		safe.Offset = 0
		return badAnswer("%s %s: decoding response: %w", method, route, &safe)
	case *json.UnmarshalTypeError:
		return badAnswer("%s %s: decoding response: %w", method, route, answerSafe(e, target))
	case *json.InvalidUnmarshalError:
		if e.Type == reflect.TypeOf(target) {
			return fmt.Errorf("plexapi: %s %s: decoding response: %w", method, route, e)
		}
	}
	// Permanent keeps the refusal terminal under a caller's MarkTransient or
	// AttemptTimeout and past the rate-limit options; Error delegates, so the
	// message a consumer logs is answerDecodeError's own.
	return httpclient.Permanent(&answerDecodeError{method: method, route: route, cause: err})
}

// answerDecodeError reports an answer a field's own unmarshaler refused. It
// renders the route and the failure and no part of the cause: that text
// belongs to the field's type rather than to this package, and a server or a
// proxy chooses the bytes it quotes, which can carry a credential into a
// consumer's logs. Unwrap keeps the cause, so a caller who owns the type
// reads its detail deliberately instead of through every line logged.
type answerDecodeError struct {
	cause  error
	method string
	route  string
}

func (e *answerDecodeError) Error() string {
	return fmt.Sprintf("plexapi: %s %s: decoding response: a field's type refused the answer's value",
		e.method, e.route)
}

// GoString keeps %#v to the message, which would otherwise print the cause.
func (e *answerDecodeError) GoString() string { return e.Error() }

func (e *answerDecodeError) Unwrap() error { return e.cause }

var _ httpclient.Transient = (*answerDecodeError)(nil)

// IsTransient is false: the field refused a value the server holds, which a
// retry reads again until the item changes.
func (*answerDecodeError) IsTransient() bool { return false }

// answerSafe returns ute carrying only the strings and the type this package
// can establish as its own, decoded into target. encoding/json puts a failed
// value's text in Value and a map key in Field, and a field type returning
// this type builds every one of its fields itself, so each is kept only where
// its provenance holds: Value as a kind word encoding/json writes, Struct as
// the name of the root type decoded into, Field through safeFieldPath, Type
// through answerType, and Err as a strconv sentinel. Offset is dropped, like
// every value no declaration of ours reaches.
func answerSafe(ute *json.UnmarshalTypeError, target any) error {
	t := reflect.TypeOf(target)
	safe := &json.UnmarshalTypeError{
		Value:  jsonKindWord(ute.Value),
		Type:   answerType(t, ute.Type),
		Struct: rootTypeName(t, ute.Struct),
		Field:  safeFieldPath(t, ute.Field),
	}
	if errors.Is(ute.Err, strconv.ErrSyntax) {
		safe.Err = strconv.ErrSyntax
	} else if errors.Is(ute.Err, strconv.ErrRange) {
		safe.Err = strconv.ErrRange
	}
	return safe
}

// answerType returns want when it is identical to a type the target reaches,
// and the type decoded into otherwise. reflect.Type is an interface, so a
// field type can satisfy it with a String of the answer's own bytes, or build
// a real type with reflect.StructOf out of an identifier taken from them, and
// only identity with a declared type establishes that the name rendered is
// not the answer's. The replacement is never nil, because UnmarshalTypeError's
// own Error dereferences Type.
func answerType(t, want reflect.Type) reflect.Type {
	if want != nil && reaches(t, want, map[reflect.Type]bool{}) {
		return want
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// reaches reports whether want is t or a type the decoder walks into from t:
// a pointer, slice or array element, a map key or element, or an exported
// field, which are the types encoding/json can name in an error of its own.
// seen bounds a type that holds itself.
func reaches(t, want reflect.Type, seen map[reflect.Type]bool) bool {
	if t == want {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return reaches(t.Elem(), want, seen)
	case reflect.Map:
		return reaches(t.Key(), want, seen) || reaches(t.Elem(), want, seen)
	case reflect.Struct:
		for _, f := range reflect.VisibleFields(t) {
			if f.IsExported() && reaches(f.Type, want, seen) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// jsonKindWord returns the leading word of an UnmarshalTypeError's Value when
// it is one of the six encoding/json writes there, and "" otherwise: whatever
// follows that word is the answer's own text, and a value naming no kind came
// from a type that wrote the whole string itself.
func jsonKindWord(value string) string {
	kind, _, _ := strings.Cut(value, " ")
	switch kind {
	case jsonKindBool, jsonKindNumber, jsonKindString, jsonKindArray, jsonKindObject, jsonKindNull:
		return kind
	}
	return ""
}

// rootTypeName returns name when it names the type decoded into, which is the
// type encoding/json names in Struct, and "" otherwise.
func rootTypeName(t reflect.Type, name string) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if name == t.Name() {
		return name
	}
	return ""
}

// safeFieldPath walks field, the dotted path an UnmarshalTypeError names, down
// t, the type decoded into, keeping a segment the type itself names (a struct
// field's JSON name) and writing {key} for a map key and {index} for a slice
// or array index. Once a segment matches nothing the type names, the rest is
// written as {key} too. Every caller decodes into a pointer, so no step of the
// walk sees a nil type.
func safeFieldPath(t reflect.Type, field string) string {
	if field == "" {
		return ""
	}
	segs := strings.Split(field, ".")
	for i, seg := range segs {
		var next reflect.Type
		segs[i], next = fieldStep(t, seg)
		if next == nil {
			for j := i; j < len(segs); j++ {
				segs[j] = "{key}"
			}
			break
		}
		t = next
	}
	return strings.Join(segs, ".")
}

// fieldStep is one segment of safeFieldPath: how the segment renders and the
// type it leads to, "" and nil when t names no such segment, where the walk
// stops. An index is written as a placeholder like a map key, because
// encoding/json's own indexes are digits and so is a value a field type puts
// there, which no test on the segment's own characters can tell apart.
func fieldStep(t reflect.Type, seg string) (string, reflect.Type) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Struct:
		return jsonFieldType(t, seg)
	case t.Kind() == reflect.Map:
		return "{key}", t.Elem()
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		return "{index}", t.Elem()
	}
	return "", nil
}

// jsonFieldType returns the JSON name this package declares for the field
// encoding/json decodes name into, its tag or its Go name, and that field's
// type; "" and nil when t declares no such field. The name returned is the
// declaration's own spelling rather than the segment it matched, which
// encoding/json matches case-insensitively, so a fold variant of a name we
// declare renders as the bytes we wrote.
func jsonFieldType(t reflect.Type, name string) (string, reflect.Type) {
	for _, f := range reflect.VisibleFields(t) {
		if !f.IsExported() {
			continue
		}
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case tag == "-":
			continue
		case tag == "" && f.Anonymous:
			continue
		case tag == "":
			tag = f.Name
		}
		if strings.EqualFold(tag, name) {
			return tag, f.Type
		}
	}
	return "", nil
}

// firstNonSpaceByte reports whether r holds a byte that is not JSON
// whitespace before its reads end.
func firstNonSpaceByte(r io.Reader) bool {
	var b [1]byte
	for {
		n, err := r.Read(b[:])
		if n > 0 && !isJSONSpace(b[0]) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// isJSONSpace reports whether b is one of the four bytes JSON counts as
// whitespace (RFC 8259 section 2), the only bytes that can follow a value
// without being data.
func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// countingReader latches the first terminal result, io.EOF or a read error,
// so the drain after the decode can neither make a failed transfer read as
// complete nor fail a body that ended. first is the first byte that is not
// whitespace, 0 before one came.
type countingReader struct {
	r     io.Reader
	err   error
	n     int64
	eof   bool
	first byte
}

func (cr *countingReader) Read(p []byte) (int, error) {
	if cr.err != nil {
		return 0, cr.err
	}
	if cr.eof {
		return 0, io.EOF
	}
	n, err := cr.r.Read(p)
	cr.n += int64(n)
	if cr.first == 0 {
		if i := slices.IndexFunc(p[:n], func(b byte) bool { return !isJSONSpace(b) }); i >= 0 {
			cr.first = p[i]
		}
	}
	switch {
	case err == io.EOF: //nolint:errorlint // io.Reader returns io.EOF itself; anything else is a failed read
		cr.eof = true
	case err != nil:
		cr.err = err
	}
	return n, err
}

// Get decodes a server-relative path's JSON answer into your result, for an
// endpoint with no typed method, under the same path guard and body cap and,
// on the built-in transport, the same redirect refusal and retries. A body that is
// not one JSON value is an error, *UnknownAnswerError unless it starts as an object,
// which can be a damaged answer of Plex. It judges no more: an empty body leaves
// result as it was, and null, {} or a list is for result's type to take or refuse.
// [Client.GetInto] is that read with the envelope check.
// Its 404 is [ErrRouteNotServed] when the answer carries a nonempty
// X-Plex-Protocol header and a [StatusError] when it does not.
func (c *Client) Get(ctx context.Context, path string, result any) error {
	return c.do(ctx, http.MethodGet, path, callRoute, c.maxBody, result)
}

// GetInto is [Client.Get] into the [MC] envelope, for an endpoint without a
// typed method whose answer Plex wraps as it wraps every other: it decodes
// {"MediaContainer":...} into the caller-owned type T and refuses an answer
// that carried no envelope at all, an empty body, null, {} or a list, with
// *UnknownAnswerError. Its out parameter is typed, so the check is the
// compiler's and holds whatever T is. A 404 classifies as on Get.
//
// A generic METHOD (Go 1.27): wrap it in a non-generic method to mock it.
func (c *Client) GetInto[T any](ctx context.Context, path string, out *MC[T]) error {
	return readEnvelope(ctx, c, http.MethodGet, path, callRoute, c.maxBody, out)
}

// put issues a PUT (no body) and discards the response. Never retried.
func (c *Client) put(ctx context.Context, path string, kind callKind) error {
	return c.do(ctx, http.MethodPut, path, kind, c.maxBody, nil)
}

// FetchMetadata fetches a general-cap endpoint and decodes the
// {"MediaContainer":{"Metadata":[...]}} envelope into the caller-owned item
// type T; FetchMetadataList takes the ListPath builders. A 404's class follows
// the path's builder ([Path]), and an answer carrying no MediaContainer
// envelope is *UnknownAnswerError whatever the path named. Its rows are a
// listing, never one item's answer.
//
// A generic METHOD (Go 1.27): wrap it in a non-generic method to mock it.
func (c *Client) FetchMetadata[T any](ctx context.Context, path Path) ([]T, error) {
	var resp MC[struct {
		Metadata []T `json:"Metadata"`
	}]
	if err := fetchPath(ctx, c, path, &resp); err != nil {
		return nil, err
	}
	return resp.MediaContainer.Metadata, nil
}

// envelopelessAnswer reports a 200 that carried no MediaContainer envelope at
// all: an empty body, null, {} or another JSON value, which the decoder refused
// with cause. Decoding such an answer into the envelope's
// value yields that value's zero and a nil error, the same answer a server
// holding nothing gives, and a caller rebuilding an index from a listing, or
// pinning the server from its identity, cannot then tell a wrong base URL or
// a non-Plex JSON origin from content that went away.
func envelopelessAnswer(method, route string, cause error) *UnknownAnswerError {
	return &UnknownAnswerError{
		Method: method,
		Path:   route,
		Code:   http.StatusOK,
		flaw:   answerEnvelopeless,
		cause:  cause,
	}
}

// trailingDataAnswer reports a 200 whose body held data after its JSON value:
// two concatenated answers, a stream of JSON values, or an error page appended
// to an envelope. Only a wrong base URL, a non-Plex origin or an intermediary
// writes one, and no read can use it, which is the unknown answer every other
// unusable 200 already returns; an untyped error here classified as transient
// at a consumer, so a refresh loop re-asked forever behind a warning.
func trailingDataAnswer(method, route string) *UnknownAnswerError {
	return &UnknownAnswerError{
		Method: method,
		Path:   route,
		Code:   http.StatusOK,
		flaw:   answerTrailingData,
	}
}

// valuelessAnswer reports a 200 whose non-empty body starts no JSON value:
// whitespace alone. The transfer finished, so the same origin answers it the
// same way, which makes it a complete answer no read can use rather than a cut
// one; a zero-byte body beside it already answers an unknown answer, and a
// proxy writes the two interchangeably.
func valuelessAnswer(method, route string) *UnknownAnswerError {
	return &UnknownAnswerError{
		Method: method,
		Path:   route,
		Code:   http.StatusOK,
		flaw:   answerValueless,
	}
}

// countlessAnswer reports a 200 whose envelope carried no totalSize where a
// count is what the read asks for. The field is what the count is read from,
// so its absence counts nothing: reading it as 0 would hand a consumer the
// number it alerts on, and an intermediary that strips the field answers
// exactly like a section whose items went away.
func countlessAnswer(method, route string) *UnknownAnswerError {
	return &UnknownAnswerError{
		Method: method,
		Path:   route,
		Code:   http.StatusOK,
		flaw:   answerCountless,
	}
}

// identitylessAnswer reports a 200 whose identity envelope carried no
// machineIdentifier, or an empty one. The identifier is what a caller pins the
// server with, so "" would match the next answer that names no server and
// refuse the real one.
func identitylessAnswer(method, route string) *UnknownAnswerError {
	return &UnknownAnswerError{
		Method: method,
		Path:   route,
		Code:   http.StatusOK,
		flaw:   answerIdentityless,
	}
}

// FetchMetadataByKey is [Client.Metadata] into the caller-owned item type T,
// with the same key check and the same classes for a refused answer.
//
// A generic METHOD (Go 1.27): wrap it in a non-generic method to mock it.
func (c *Client) FetchMetadataByKey[T any](ctx context.Context, key RatingKey) (*T, error) {
	return fetchByKey[T](ctx, c, key)
}

// FetchMetadataList is FetchMetadata under the large-listing read cap
// (WithMaxListBodyBytes). It accepts only ListPath, every one of which a
// listing builder produced from a validated section key, so a 404 for one is
// *UnknownAnswerError; a zero ListPath carries no path and is refused before
// any request.
func (c *Client) FetchMetadataList[T any](ctx context.Context, path ListPath) ([]T, error) {
	var resp MC[struct {
		Metadata []T `json:"Metadata"`
	}]
	if err := fetchList(ctx, c, path, &resp); err != nil {
		return nil, err
	}
	return resp.MediaContainer.Metadata, nil
}

// FetchDirectory fetches a general-cap endpoint and decodes the
// {"MediaContainer":{"Directory":[...]}} envelope (library sections) into
// the caller-owned type T. A 404 classifies as on FetchMetadata, and an answer
// carrying no envelope at all (an empty body, null, {}) is
// *UnknownAnswerError with Code 200: it holds no section list, which is not
// the same answer as an envelope listing no section, and a wrong base URL or a
// non-Plex JSON origin answers exactly that way.
func (c *Client) FetchDirectory[T any](ctx context.Context, path Path) ([]T, error) {
	var resp MC[struct {
		Directory []T `json:"Directory"`
	}]
	if err := fetchPath(ctx, c, path, &resp); err != nil {
		return nil, err
	}
	return resp.MediaContainer.Directory, nil
}

// fetchByKey is the core behind FetchMetadataByKey and Client.Metadata: it
// reads the single-item path for key and returns the row carrying that key.
// Rows arrive raw and only the matching one is decoded into T, so an answer
// holding other rows proves it holds the asked key before the caller reads
// one. It is the one site that turns a complete answer without the key into
// *UnknownAnswerError.
func fetchByKey[T any](ctx context.Context, c *Client, key RatingKey) (*T, error) {
	path, err := metadataPath(key)
	if err != nil {
		return nil, err
	}
	rows, err := c.FetchMetadata[json.RawMessage](ctx, path)
	if err != nil {
		return nil, err
	}
	route := requestRoute(path.path)
	for _, row := range rows {
		var probe struct {
			RatingKey string `json:"ratingKey"`
		}
		if err := json.Unmarshal(row, &probe); err != nil {
			return nil, decodeFailure(http.MethodGet, route, err, &probe)
		}
		if probe.RatingKey != key.String() {
			continue
		}
		var item T
		if err := json.Unmarshal(row, &item); err != nil {
			return nil, decodeFailure(http.MethodGet, route, err, &item)
		}
		return &item, nil
	}
	return nil, &UnknownAnswerError{
		Method:      http.MethodGet,
		Path:        route,
		Code:        http.StatusOK,
		namedObject: true,
		flaw:        answerKeyless,
	}
}
