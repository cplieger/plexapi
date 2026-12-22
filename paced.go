package plexapi

import (
	"context"
	"net/http"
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

type pacedTransport struct {
	next http.RoundTripper
}

func (t pacedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if wait, _ := ctx.Value(paceKey{}).(func(context.Context)); wait != nil {
		wait(ctx)
		if err := ctx.Err(); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
		}
	}
	return t.next.RoundTrip(req)
}
