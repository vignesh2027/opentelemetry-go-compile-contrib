// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func setupTracer(t *testing.T) (*tracetest.SpanRecorder, trace.Tracer) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return sr, tp.Tracer("test")
}

// weave stands in for the injected hooks. otelc wraps (*chi.Mux).routeHTTP,
// which runs after a router's middleware, and chi.Mux.Use installs a
// middleware that wraps the same call, so a middleware registered first on a
// router calls the hooks at the same moments with the same arguments. Every
// router a request passes through, the root and each mounted sub-router,
// needs it.
func weave(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ictx := hooktest.NewMockHookContext((*chi.Mux)(nil), w, r)
		BeforeRouteHTTP(ictx, nil, w, r)
		next.ServeHTTP(w, r)
		AfterRouteHTTP(ictx) //nolint:contextcheck // the hook gets its request from the hook context
	})
}

// newRouter returns a router with the hooks installed. Register nothing on it
// before this call, because chi requires middleware to come first.
func newRouter() *chi.Mux {
	r := chi.NewRouter()
	r.Use(weave)
	return r
}

func ok(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func attrsOf(span sdktrace.ReadOnlySpan) map[string]any {
	attrs := map[string]any{}
	for _, a := range span.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	return attrs
}

// serve sends one request through h with a recording span in its context, as
// the net/http server instrumentation provides, and returns the ended span and
// the response status.
func serve(t *testing.T, h http.Handler, method, target string) (sdktrace.ReadOnlySpan, int) {
	t.Helper()
	sr, tr := setupTracer(t)
	_, span := tr.Start(context.Background(), method)
	req := httptest.NewRequest(method, target, nil).
		WithContext(trace.ContextWithSpan(context.Background(), span))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	span.End()
	require.Len(t, sr.Ended(), 1)
	return sr.Ended()[0], rec.Code
}

func unmatchedCount() int {
	n := 0
	unmatched.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}

func TestAfterRouteHTTP_NamesSpanAfterRoutePattern(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(r *chi.Mux)
		method    string
		target    string
		wantName  string
		wantRoute string
	}{
		{
			name:      "static path",
			setup:     func(r *chi.Mux) { r.Get("/health", ok) },
			method:    http.MethodGet,
			target:    "/health",
			wantName:  "GET /health",
			wantRoute: "/health",
		},
		{
			name:      "path parameter",
			setup:     func(r *chi.Mux) { r.Get("/users/{id}", ok) },
			method:    http.MethodGet,
			target:    "/users/42",
			wantName:  "GET /users/{id}",
			wantRoute: "/users/{id}",
		},
		{
			name:      "parameter with a regular expression keeps the pattern",
			setup:     func(r *chi.Mux) { r.Get("/users/{id:[0-9]+}", ok) },
			method:    http.MethodGet,
			target:    "/users/42",
			wantName:  "GET /users/{id:[0-9]+}",
			wantRoute: "/users/{id:[0-9]+}",
		},
		{
			name:      "query string is not part of the route",
			setup:     func(r *chi.Mux) { r.Get("/search", ok) },
			method:    http.MethodGet,
			target:    "/search?q=otel&page=2",
			wantName:  "GET /search",
			wantRoute: "/search",
		},
		{
			name:      "wildcard route",
			setup:     func(r *chi.Mux) { r.Get("/files/*", ok) },
			method:    http.MethodGet,
			target:    "/files/a/b/c.txt",
			wantName:  "GET /files/*",
			wantRoute: "/files/*",
		},
		{
			name:      "route registered for any method",
			setup:     func(r *chi.Mux) { r.HandleFunc("/ping", ok) },
			method:    http.MethodPatch,
			target:    "/ping",
			wantName:  "PATCH /ping",
			wantRoute: "/ping",
		},
		{
			name: "route in a group",
			setup: func(r *chi.Mux) {
				r.Group(func(r chi.Router) {
					r.Use(func(next http.Handler) http.Handler { return next })
					r.Get("/grouped/{name}", ok)
				})
			},
			method:    http.MethodGet,
			target:    "/grouped/x",
			wantName:  "GET /grouped/{name}",
			wantRoute: "/grouped/{name}",
		},
		{
			name: "route behind With middleware",
			setup: func(r *chi.Mux) {
				r.With(func(next http.Handler) http.Handler { return next }).Get("/with/{id}", ok)
			},
			method:    http.MethodGet,
			target:    "/with/9",
			wantName:  "GET /with/{id}",
			wantRoute: "/with/{id}",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			router := newRouter()
			tc.setup(router)

			span, _ := serve(t, router, tc.method, tc.target)
			assert.Equal(t, tc.wantName, span.Name())
			assert.Equal(t, tc.wantRoute, attrsOf(span)["http.route"])
		})
	}
}

func TestAfterRouteHTTP_NestedRoutersUseTheFullPattern(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(r *chi.Mux)
		target    string
		wantRoute string
	}{
		{
			name: "Route nested twice",
			setup: func(r *chi.Mux) {
				r.Route("/api", func(r chi.Router) {
					r.Use(weave)
					r.Route("/v1", func(r chi.Router) {
						r.Use(weave)
						r.Get("/users/{id}", ok)
					})
				})
			},
			target:    "/api/v1/users/7",
			wantRoute: "/api/v1/users/{id}",
		},
		{
			name: "Mount of a router",
			setup: func(r *chi.Mux) {
				sub := newRouter()
				sub.Get("/orders/{orderID}/items/{itemID}", ok)
				r.Mount("/shop", sub)
			},
			target:    "/shop/orders/1/items/2",
			wantRoute: "/shop/orders/{orderID}/items/{itemID}",
		},
		{
			name: "parameter in the mount prefix",
			setup: func(r *chi.Mux) {
				sub := newRouter()
				sub.Get("/projects/{projectID}", ok)
				r.Mount("/orgs/{orgID}", sub)
			},
			target:    "/orgs/acme/projects/9",
			wantRoute: "/orgs/{orgID}/projects/{projectID}",
		},
		{
			name: "root of a sub-router has no trailing slash",
			setup: func(r *chi.Mux) {
				r.Route("/users", func(r chi.Router) {
					r.Use(weave)
					r.Get("/", ok)
				})
			},
			target:    "/users/",
			wantRoute: "/users",
		},
		{
			name: "wildcard inside a sub-router",
			setup: func(r *chi.Mux) {
				r.Route("/assets", func(r chi.Router) {
					r.Use(weave)
					r.Get("/*", ok)
				})
			},
			target:    "/assets/css/site.css",
			wantRoute: "/assets/*",
		},
		{
			name: "mounted http.Handler that is not a chi router",
			setup: func(r *chi.Mux) {
				r.Mount("/static", http.HandlerFunc(ok))
			},
			target:    "/static/app.js",
			wantRoute: "/static/*",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			router := newRouter()
			tc.setup(router)

			span, status := serve(t, router, http.MethodGet, tc.target)
			require.Equal(t, http.StatusOK, status)
			assert.Equal(t, "GET "+tc.wantRoute, span.Name())
			assert.Equal(t, tc.wantRoute, attrsOf(span)["http.route"])
			assert.Zero(t, unmatchedCount())
		})
	}
}

func TestAfterRouteHTTP_NoMatchLeavesSpanUntouched(t *testing.T) {
	newTree := func() *chi.Mux {
		r := newRouter()
		r.Get("/users/{id}", ok)
		r.Route("/api", func(r chi.Router) {
			r.Use(weave)
			r.Get("/items/{id}", ok)
			r.Route("/deep", func(r chi.Router) {
				r.Use(weave)
				r.Get("/leaf", ok)
			})
		})
		return r
	}

	tests := []struct {
		name       string
		method     string
		target     string
		wantStatus int
	}{
		{"unknown path", http.MethodGet, "/nope", http.StatusNotFound},
		{"method not allowed", http.MethodPost, "/users/1", http.StatusMethodNotAllowed},
		{"method chi does not route", "BREW", "/users/1", http.StatusMethodNotAllowed},
		{"unknown path inside a mounted router", http.MethodGet, "/api/missing", http.StatusNotFound},
		{"unknown path two routers deep", http.MethodGet, "/api/deep/missing", http.StatusNotFound},
		{"method not allowed inside a mounted router", http.MethodDelete, "/api/items/3", http.StatusMethodNotAllowed},
		{"method not allowed two routers deep", http.MethodPut, "/api/deep/leaf", http.StatusMethodNotAllowed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			span, status := serve(t, newTree(), tc.method, tc.target)
			require.Equal(t, tc.wantStatus, status)
			assert.Equal(t, tc.method, span.Name(),
				"the mount point must not be reported as the route")
			assert.NotContains(t, attrsOf(span), "http.route")
			assert.Zero(t, unmatchedCount(), "the marker must not outlive the request")
		})
	}
}

func TestAfterRouteHTTP_CustomNotFoundHandlerStillCountsAsNoMatch(t *testing.T) {
	router := newRouter()
	router.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	})
	router.Route("/api", func(r chi.Router) {
		r.Use(weave)
		r.Get("/items", ok)
	})

	span, status := serve(t, router, http.MethodGet, "/api/other")
	require.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "GET", span.Name())
	assert.NotContains(t, attrsOf(span), "http.route")
}

// chi pools the chi.Context it creates for a request, so the next request
// through the same router can get a context an earlier request used. A miss in
// a sub-router must not leak into it.
func TestAfterRouteHTTP_PooledContextDoesNotInheritAMiss(t *testing.T) {
	router := newRouter()
	router.Route("/api", func(r chi.Router) {
		r.Use(weave)
		r.Get("/items/{id}", ok)
	})

	for i := range 20 {
		missSpan, status := serve(t, router, http.MethodGet, fmt.Sprintf("/api/missing/%d", i))
		require.Equal(t, http.StatusNotFound, status)
		assert.Equal(t, "GET", missSpan.Name())

		hitSpan, status := serve(t, router, http.MethodGet, fmt.Sprintf("/api/items/%d", i))
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "GET /api/items/{id}", hitSpan.Name())
		assert.Equal(t, "/api/items/{id}", attrsOf(hitSpan)["http.route"])
	}
}

// A request whose handler panics never reaches AfterRouteHTTP, so the marker a
// sub-router left would stay. The next BeforeRouteHTTP for the outermost
// router drops it when chi hands the same pooled Context out again.
func TestBeforeRouteHTTP_DropsMarkerLeftByAbortedRequest(t *testing.T) {
	rctx := chi.NewRouteContext()
	unmatched.Store(rctx, struct{}{})
	t.Cleanup(func() { unmatched.Delete(rctx) })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	BeforeRouteHTTP(hooktest.NewMockHookContext((*chi.Mux)(nil), nil, req), nil, nil, req)

	_, stillThere := unmatched.Load(rctx)
	assert.False(t, stillThere)
}

func TestBeforeRouteHTTP_KeepsMarkerInsideAMountedRouter(t *testing.T) {
	rctx := chi.NewRouteContext()
	rctx.RoutePatterns = []string{"/api/*"}
	unmatched.Store(rctx, struct{}{})
	t.Cleanup(func() { unmatched.Delete(rctx) })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	BeforeRouteHTTP(hooktest.NewMockHookContext((*chi.Mux)(nil), nil, req), nil, nil, req)

	_, stillThere := unmatched.Load(rctx)
	assert.True(t, stillThere, "only the outermost router may clear the marker")
}

func TestAfterRouteHTTP_ConcurrentRequests(t *testing.T) {
	sr, tr := setupTracer(t)
	router := newRouter()
	router.Route("/api", func(r chi.Router) {
		r.Use(weave)
		r.Get("/items/{id}", ok)
	})
	router.Get("/users/{id}", ok)

	const workers, perWorker = 8, 50
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range perWorker {
				var target string
				switch (w + i) % 3 {
				case 0:
					target = fmt.Sprintf("/api/missing/%d", i)
				case 1:
					target = fmt.Sprintf("/api/items/%d", i)
				default:
					target = fmt.Sprintf("/users/%d", i)
				}
				_, span := tr.Start(context.Background(), http.MethodGet)
				req := httptest.NewRequest(http.MethodGet, target, nil).
					WithContext(trace.ContextWithSpan(context.Background(), span))
				router.ServeHTTP(httptest.NewRecorder(), req)
				span.End()
			}
		})
	}
	wg.Wait()

	ended := sr.Ended()
	require.Len(t, ended, workers*perWorker)
	for _, span := range ended {
		switch span.Name() {
		case "GET", "GET /users/{id}", "GET /api/items/{id}":
		default:
			t.Errorf("unexpected span name %q", span.Name())
		}
	}
	assert.Zero(t, unmatchedCount())
}

func TestAfterRouteHTTP_SpanNotRecording(t *testing.T) {
	router := newRouter()
	router.Get("/users/{id}", ok)

	// A request with no span, and one with a span that has ended, must not
	// panic and must not leave state behind.
	require.NotPanics(t, func() {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/users/1", nil))
	})

	sr, tr := setupTracer(t)
	_, ended := tr.Start(context.Background(), "GET")
	ended.End()
	req := httptest.NewRequest(http.MethodGet, "/users/2", nil).
		WithContext(trace.ContextWithSpan(context.Background(), ended))
	require.NotPanics(t, func() { router.ServeHTTP(httptest.NewRecorder(), req) })
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name())

	// A later request that does carry a recording span is still enriched.
	span, _ := serve(t, router, http.MethodGet, "/users/3")
	assert.Equal(t, "GET /users/{id}", span.Name())
}

func TestHooks_NilAndMissingArguments(t *testing.T) {
	assert.NotPanics(t, func() {
		BeforeRouteHTTP(hooktest.NewMockHookContext(), nil, nil, nil)
	})

	// A request that never went through a chi router has no chi.Context.
	plain := httptest.NewRequest(http.MethodGet, "/", nil)
	assert.NotPanics(t, func() {
		ictx := hooktest.NewMockHookContext((*chi.Mux)(nil), nil, plain)
		BeforeRouteHTTP(ictx, nil, nil, plain)
		AfterRouteHTTP(ictx)
	})

	// AfterRouteHTTP without a matching BeforeRouteHTTP does nothing.
	assert.NotPanics(t, func() {
		AfterRouteHTTP(hooktest.NewMockHookContext((*chi.Mux)(nil), nil, plain))
	})

	// callState present but the request parameter missing.
	assert.NotPanics(t, func() {
		ictx := hooktest.NewMockHookContext((*chi.Mux)(nil))
		ictx.SetData(callState{})
		AfterRouteHTTP(ictx)
	})
}

func TestAfterRouteHTTP_DisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "chi")

	router := newRouter()
	router.Get("/users/{id}", ok)

	span, status := serve(t, router, http.MethodGet, "/users/42")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "GET", span.Name())
	assert.NotContains(t, attrsOf(span), "http.route")
}

func TestAfterRouteHTTP_NotInEnabledList(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")

	router := newRouter()
	router.Get("/users/{id}", ok)

	span, _ := serve(t, router, http.MethodGet, "/users/42")
	assert.Equal(t, "GET", span.Name())
}

func TestAfterRouteHTTP_EnabledList(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "chi")

	router := newRouter()
	router.Get("/users/{id}", ok)

	span, _ := serve(t, router, http.MethodGet, "/users/42")
	assert.Equal(t, "GET /users/{id}", span.Name())
}

// The gate is read once, in BeforeRouteHTTP, and AfterRouteHTTP follows that
// decision, so a variable that changes while a request is in flight cannot make
// the pair disagree.
func TestAfterRouteHTTP_FollowsTheDecisionOfTheBeforeHook(t *testing.T) {
	sr, tr := setupTracer(t)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ictx := hooktest.NewMockHookContext((*chi.Mux)(nil), w, r)
			BeforeRouteHTTP(ictx, nil, w, r)
			next.ServeHTTP(w, r)
			t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "chi")
			AfterRouteHTTP(ictx) //nolint:contextcheck // the hook gets its request from the hook context
		})
	})
	router.Get("/users/{id}", ok)

	_, span := tr.Start(context.Background(), http.MethodGet)
	req := httptest.NewRequest(http.MethodGet, "/users/1", nil).
		WithContext(trace.ContextWithSpan(context.Background(), span))
	router.ServeHTTP(httptest.NewRecorder(), req)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/{id}", sr.Ended()[0].Name())
}
