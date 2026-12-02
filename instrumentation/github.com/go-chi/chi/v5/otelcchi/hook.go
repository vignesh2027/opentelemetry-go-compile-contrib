// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// requestIndex is the position of the *http.Request in the parameters of
// (*chi.Mux).routeHTTP. The receiver is parameter 0.
const requestIndex = 2

// callState is what BeforeRouteHTTP hands to AfterRouteHTTP through the hook
// context: how many patterns the request's chi.Context held when this router
// started. Its absence means the before hook did nothing, and the after hook
// must do nothing too.
type callState struct {
	patterns int
}

// unmatched holds the chi.Context of every request in which a mounted
// sub-router found no route, so the outer router does not report the mount
// point as the route. Keys are removed by the outermost AfterRouteHTTP, or by
// the next BeforeRouteHTTP that sees the pooled chi.Context again. The zero
// value is ready before package initialization has run, as the instrument
// guide requires.
//
//nolint:gochecknoglobals // per-request state must outlive a single hook call; shared by every request
var unmatched sync.Map

// BeforeRouteHTTP runs before (*chi.Mux).routeHTTP, once for every router the
// request passes through: the root router and each mounted sub-router.
func BeforeRouteHTTP(ictx hook.HookContext, _ *chi.Mux, _ http.ResponseWriter, r *http.Request) {
	// A request served during package initialization is skipped. See
	// runtime.Ready.
	if !runtime.Ready() || !enabled() {
		return
	}
	if r == nil {
		return
	}
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return
	}
	if len(rctx.RoutePatterns) == 0 {
		// The outermost router. chi pools its Context, so drop anything a
		// request that panicked left behind.
		unmatched.Delete(rctx)
	}
	ictx.SetData(callState{patterns: len(rctx.RoutePatterns)})
}

// AfterRouteHTTP runs after (*chi.Mux).routeHTTP returns. chi has matched the
// route by then and appended its pattern to chi.Context.RoutePatterns, and
// every sub-router has finished, so RoutePattern joins the patterns of all
// routers into the full one, for example "/api/v1/users/{id}". Only the
// outermost router names the span.
func AfterRouteHTTP(ictx hook.HookContext) {
	state, ok := ictx.GetData().(callState)
	if !ok {
		return
	}
	r, _ := ictx.GetParam(requestIndex).(*http.Request)
	if r == nil {
		return
	}
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return
	}

	// Each router that finds a route appends one pattern. A router that did
	// not (404, 405, or a method chi does not route) leaves the count as it was.
	matched := len(rctx.RoutePatterns) > state.patterns

	if state.patterns > 0 {
		// A mounted sub-router. When it found nothing, the outer router only
		// matched the mount point, which is not a route worth reporting.
		if !matched {
			unmatched.Store(rctx, struct{}{})
		}
		return
	}

	if _, subRouterMissed := unmatched.LoadAndDelete(rctx); subRouterMissed || !matched {
		return
	}

	span := trace.SpanFromContext(r.Context())
	if !span.IsRecording() {
		return
	}
	route := rctx.RoutePattern()
	if route == "" {
		return
	}

	span.SetName(httpsemconv.HTTPServerSpanName(r.Method, route))
	span.SetAttributes(semconv.HTTPRoute(route))
	runtime.Logger().Debug("chi route resolved", "route", route)
}
