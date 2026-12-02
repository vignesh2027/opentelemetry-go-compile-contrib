// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package server enriches the net/http server span with the route pattern
// matched by go-chi/chi. See schemas/otelc-contrib/groups/chi.yaml for the
// emission contract.
package server

import (
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// instrumentationKey names this instrumentation for
// OTEL_GO_ENABLED_INSTRUMENTATIONS / OTEL_GO_DISABLED_INSTRUMENTATIONS.
// chi only enriches the span created by the net/http server instrumentation,
// so it carries its own key: disabling chi drops the route enrichment while
// leaving HTTP server spans in place.
const instrumentationKey = "chi"

// enabled reports whether the instrumentation is switched on at runtime.
func enabled() bool {
	return runtime.Instrumented(instrumentationKey)
}
