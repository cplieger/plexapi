package plexapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/go/outbound/rest"
)

var (
	// ErrKey is a token [New], [Client.ForToken] or [NewTV] does not take. The
	// text around it says why and never repeats it.
	ErrKey = errors.New("the Plex token")
	// ErrArgument is an argument a call does not take, so nothing was sent.
	// The text around it names the argument and the rule, never the value.
	ErrArgument = errors.New("not a valid argument")
	// ErrRouteNotServed is Plex's own 404 for a route that names no item,
	// library or media part, such as the statistics of a server without Plex
	// Pass. The *[rest.RefusedError] is in it too. A 404 that something else
	// wrote, such as a proxy, is the RefusedError alone.
	ErrRouteNotServed = errors.New("this Plex server does not serve the route")
)

// notFoundPage is the body of every 404 Plex writes (testdata/answers). For a
// key it does not hold it is the same, so there it says nothing about the route.
const notFoundPage = "<html><head><title>Not Found</title></head><body><h1>404 Not Found</h1></body></html>"

func routeError(r rest.Request, err error) error {
	refused, ok := errors.AsType[*rest.RefusedError](err)
	if ok && statusCode(err) == http.StatusNotFound && string(refused.Said()) == notFoundPage && !strings.Contains(r.Route, "/{") {
		return fmt.Errorf("%w: %w", ErrRouteNotServed, err)
	}
	return err
}

func statusCode(err error) int {
	if status, ok := errors.AsType[*httpclient.StatusError](err); ok {
		return status.Code
	}
	return 0
}

func refuse(argument, rule string) error {
	return fmt.Errorf("%w: %s %s", ErrArgument, argument, rule)
}

// flaw is what makes an answer unusable although it is JSON of the right shape:
// nothing a Plex server writes, such as an item without its key.
type flaw struct{ field, text string }

func (f flaw) err() error { return rest.NewAnswerError(f.field, f.text) }

func unusable(r rest.Request, f flaw) error { return at(r, f.err()) }

const (
	inRows  = "/MediaContainer/Metadata"
	inCount = "/MediaContainer/totalSize"
)

var (
	noEnvelope  = flaw{field: "/MediaContainer", text: "it is missing; is the address right?"}
	page        = flaw{text: "it is a page and nothing Plex sends; is the address right?"}
	otherItem   = flaw{field: inRows, text: "it does not hold the item asked for"}
	brokenItem  = flaw{field: inRows + "/[]", text: "a value in the item asked for has another type"}
	noCount     = flaw{field: inCount, text: "it is missing, so nothing is counted"}
	wrongCount  = flaw{field: inCount, text: "it is below the rows sent"}
	endless     = flaw{field: inCount, text: "it grows as fast as the list is read"}
	tooManyRows = flaw{field: inRows, text: "it has more rows than asked for"}
	otherRows   = flaw{field: inRows, text: "its rows are not those of the offset asked for"}
	namelessRow = flaw{field: inRows + "/[]/ratingKey", text: "it is missing"}
)

// ReadStop says what ended a paged read before its end.
type ReadStop int

const (
	// StopNoTotal is an answer with rows and no totalSize after one that had
	// counted more.
	StopNoTotal ReadStop = iota + 1
	// StopBelowTotal is an answer without a row before the count was reached.
	StopBelowTotal
	// StopRowLimit is a list of more rows than [Client.MaxListRows].
	StopRowLimit
	// StopNoProgress is a page with the rows of the page before it, which are
	// yielded a second time.
	StopNoProgress
	// StopUnidentified is a row that came twice, so another may be missing.
	StopUnidentified
	// StopWindowUnconfirmed is a read from a [Page.Start] above 0 whose first
	// answer did not name that offset.
	StopWindowUnconfirmed
	// StopEndUnconfirmed is an answer without a row where no count says that the
	// list ends there. A [Client.WalkHistory] that yielded a row ends so at best.
	StopEndUnconfirmed
)

func (s ReadStop) String() string {
	switch s {
	case StopNoTotal:
		return "an answer with rows has no totalSize"
	case StopBelowTotal:
		return "an answer has no rows before the count is reached"
	case StopRowLimit:
		return "it has more rows than MaxListRows"
	case StopNoProgress:
		return "a page repeats the page before it"
	case StopUnidentified:
		return "a row came twice"
	case StopWindowUnconfirmed:
		return "the first answer does not name the offset asked for"
	case StopEndUnconfirmed:
		return "no count says that it ends here"
	}
	return "for no known reason"
}

// IncompleteReadError is a paged read that may lack rows. Those that came were
// yielded before it, and a row missing from them is not known to be absent.
// docs/walks.md says when each stop happens.
type IncompleteReadError struct {
	Stop ReadStop
	// Total is the highest count an answer gave, 0 for [Client.WalkHistory],
	// which does not trust it.
	Total int64
	// Read is how many rows came.
	Read int64
}

func (e *IncompleteReadError) Error() string {
	return fmt.Sprintf("the list may lack rows: %s (%d read, %d counted)", e.Stop, e.Read, e.Total)
}
