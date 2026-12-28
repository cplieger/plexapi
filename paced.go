package plexapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/cplieger/go/httpclient/v2"
)

type paceKey struct{}

// Paced returns ctx carrying wait. Each attempt a Client sends under the
// returned context first calls wait with the request's context; wait blocks
// until the attempt may go or that context ends, and an ended context ends
// the request with its error, unsent. The nearest Paced decides: it replaces
// a wait ctx already carries, and Paced(ctx, nil) sends at once. wait may be
// called from several goroutines at once.
func Paced(ctx context.Context, wait func(context.Context)) context.Context {
	return context.WithValue(ctx, paceKey{}, wait)
}

var errNoTransport = errors.New("no Client.Transport or http.DefaultTransport")

// A nil next is http.DefaultTransport, read at each call as net/http reads it
// for a client with no Transport.
type pacedTransport struct {
	next http.RoundTripper
}

func (t pacedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	var err error
	if next == nil {
		err = errNoTransport
	} else if wait, _ := ctx.Value(paceKey{}).(func(context.Context)); wait != nil {
		wait(ctx)
	}
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return httpclient.WitnessSend(next).RoundTrip(req) // proves which writes never left, one that ctx ended in the wait too
}
