// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestChiServer(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "chiserver", "go", "build", "-a")

	testCases := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		assertSpan func(t *testing.T, span ptrace.Span)
	}{
		{
			name:       "matched route is enriched with http.route",
			method:     http.MethodGet,
			path:       "/hello/OpenTelemetry",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /hello/{name}", span.Name(),
					"span name must be the route pattern, not the literal URL")

				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/hello/{name}")
				testutil.RequireAttribute(t, span, string(semconv.HTTPRequestMethodKey), "GET")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(200))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/hello/OpenTelemetry")
			},
		},
		{
			name:       "parameter with a regular expression keeps the registered pattern",
			method:     http.MethodGet,
			path:       "/orders/1234",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /orders/{id:[0-9]+}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/orders/{id:[0-9]+}")
			},
		},
		{
			name:       "route in nested routers carries every prefix",
			method:     http.MethodGet,
			path:       "/api/v1/apps/abc123",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /api/v1/apps/{appID}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/api/v1/apps/{appID}")
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/api/v1/apps/abc123")
			},
		},
		{
			name:       "root of a nested router has no trailing slash",
			method:     http.MethodGet,
			path:       "/api/v1/",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /api/v1", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/api/v1")
			},
		},
		{
			name:       "mounted router with a parameter in the mount prefix",
			method:     http.MethodGet,
			path:       "/shop/eu/orders/7/items/9",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /shop/{region}/orders/{orderID}/items/{itemID}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey),
					"/shop/{region}/orders/{orderID}/items/{itemID}")
			},
		},
		{
			name:       "5xx response carries error.type",
			method:     http.MethodGet,
			path:       fmt.Sprintf("/status/%d", http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /status/{code:[0-9]+}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(500))
				testutil.RequireAttributeExists(t, span, string(semconv.ErrorTypeKey))
			},
		},
		{
			name:       "method not allowed keeps plain method as span name",
			method:     http.MethodDelete,
			path:       "/hello/OpenTelemetry",
			wantStatus: http.StatusMethodNotAllowed,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "DELETE", span.Name(),
					"405 must not use the GET pattern as the span name")

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute, "http.route must not be set on 405")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(405))
			},
		},
		{
			name:       "unmatched route keeps plain method as span name",
			method:     http.MethodGet,
			path:       "/no-such-route",
			wantStatus: http.StatusNotFound,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET", span.Name(),
					"span name must remain the plain method when no chi route matches")

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute, "http.route must not be set when no chi route matches")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(404))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/no-such-route")
			},
		},
		{
			name:       "unmatched route inside a nested router does not report the mount point",
			method:     http.MethodGet,
			path:       "/api/v1/missing",
			wantStatus: http.StatusNotFound,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET", span.Name(),
					"the mount point /api/* is not a route")

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute, "http.route must not be set when the nested router finds nothing")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(404))
			},
		},
		{
			name:       "method not allowed inside a mounted router keeps plain method",
			method:     http.MethodPost,
			path:       "/shop/eu/orders/7/items/9",
			wantStatus: http.StatusMethodNotAllowed,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "POST", span.Name())

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute, "http.route must not be set on 405")
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f := testutil.NewTestFixture(t)
			port := testutil.FreePort(t)

			f.Start("chiserver", fmt.Sprintf("-port=%d", port))
			testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

			req, err := http.NewRequestWithContext(
				t.Context(),
				tc.method,
				fmt.Sprintf("http://127.0.0.1:%d%s", port, tc.path),
				nil,
			)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tc.wantStatus, resp.StatusCode)

			f.WaitForSpans(1)

			f.RequireTraceCount(1)
			f.RequireSpansPerTrace(1)
			span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer)
			tc.assertSpan(t, span)
		})
	}
}
