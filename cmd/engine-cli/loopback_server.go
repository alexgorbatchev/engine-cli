package main

import (
	"net/http"
	"time"
)

const (
	// Chrome opens its connection before asking whether a site may reach apps
	// on this device, and sends the request only once the person answers. The
	// wait matches the lifetime of a pairing code.
	browserPromptTimeout = 5 * time.Minute
	companionBodyTimeout = 15 * time.Second
)

func loopbackServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: browserPromptTimeout,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
}

// limitBodyTime bounds a request body from its own start. Server.ReadTimeout
// counts from the connection, so it would include the browser's prompt.
func limitBodyTime(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != http.NoBody {
			if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(companionBodyTimeout)); err != nil {
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
