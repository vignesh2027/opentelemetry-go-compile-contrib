// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main is a minimal go-chi/chi server used for e2e instrumentation testing.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

var port = flag.String("port", "8080", "port to listen on")

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func newRouter() *chi.Mux {
	r := chi.NewRouter()

	r.Get("/hello/{name}", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"message": "Hello " + chi.URLParam(req, "name")})
	})

	r.Get("/orders/{id:[0-9]+}", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"order": chi.URLParam(req, "id")})
	})

	r.Route("/api", func(r chi.Router) {
		r.Route("/v1", func(r chi.Router) {
			r.Get("/apps/{appID}", func(w http.ResponseWriter, req *http.Request) {
				writeJSON(w, http.StatusOK, map[string]string{"app": chi.URLParam(req, "appID")})
			})
			r.Get("/", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]string{"version": "v1"})
			})
		})
	})

	shop := chi.NewRouter()
	shop.Get("/orders/{orderID}/items/{itemID}", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"order": chi.URLParam(req, "orderID"),
			"item":  chi.URLParam(req, "itemID"),
		})
	})
	r.Mount("/shop/{region}", shop)

	r.Get("/status/{code:[0-9]+}", func(w http.ResponseWriter, req *http.Request) {
		code, err := strconv.Atoi(chi.URLParam(req, "code"))
		if err != nil || code < 100 || code > 599 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(code)
	})

	return r
}

func main() {
	flag.Parse()

	srv := &http.Server{
		Addr:    ":" + *port,
		Handler: newRouter(),
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
