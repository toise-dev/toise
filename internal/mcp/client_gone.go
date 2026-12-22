package mcp

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// clientRequestHeader is set by the server on every HTTP request, overwriting
// whatever the client sent.
const clientRequestHeader = "X-Toise-Client-Request"

// clientRequests associates the HTTP request that carried a tool call with the
// internal request ID visible to the tool handler. Its zero value is ready to use.
type clientRequests struct {
	contexts sync.Map
	nextID   atomic.Uint64
}

// track overwrites the client-facing header with a server-assigned ID and keeps
// the HTTP request context until done is called.
func (c *clientRequests) track(r *http.Request) (done func()) {
	id := strconv.FormatUint(c.nextID.Add(1), 10)
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	r.Header.Set(clientRequestHeader, id)
	c.contexts.Store(id, r.Context())
	return func() {
		c.contexts.Delete(id)
	}
}

type clientContextKey struct{}

// attach makes the HTTP request context available to the tool handler when the
// request carries an ID currently tracked by c.
func (c *clientRequests) attach(ctx context.Context, req *mcpsdk.CallToolRequest) context.Context {
	if req == nil || req.Extra == nil {
		return ctx
	}
	id := req.Extra.Header.Get(clientRequestHeader)
	if id == "" {
		return ctx
	}
	stored, ok := c.contexts.Load(id)
	if !ok {
		// Every HTTP call is tracked until its response ends: an id no longer
		// known means the client left before the tool started.
		gone, cancel := context.WithCancel(ctx)
		cancel()
		return context.WithValue(ctx, clientContextKey{}, gone)
	}
	clientCtx, ok := stored.(context.Context)
	if !ok || clientCtx == nil {
		return ctx
	}
	return context.WithValue(ctx, clientContextKey{}, clientCtx)
}

// untilClientGone cancels derived when the HTTP client disconnects. It is
// applied only to past-instant reads: without an event store, an abandoned
// answer can never be delivered. A write must not be cut halfway, since the
// client could no longer determine whether the write committed.
func untilClientGone(ctx context.Context) (derived context.Context, stop func()) {
	clientCtx, ok := ctx.Value(clientContextKey{}).(context.Context)
	if !ok || clientCtx == nil {
		return ctx, func() {}
	}

	derived, cancel := context.WithCancel(ctx)
	stopAfter := context.AfterFunc(clientCtx, cancel)
	return derived, func() {
		stopAfter()
		cancel()
	}
}
