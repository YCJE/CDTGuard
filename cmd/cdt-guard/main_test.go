package main

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestHealthcheckURLFollowsListenAddress(t *testing.T) {
	cases := []struct {
		listen string
		want   string
	}{
		{"127.0.0.1:43210", "http://127.0.0.1:43210/healthz"},
		{":43210", "http://127.0.0.1:43210/healthz"},
		{"0.0.0.0:43210", "http://127.0.0.1:43210/healthz"},
		{"[::]:43210", "http://[::1]:43210/healthz"},
		{"[::1]:43210", "http://[::1]:43210/healthz"},
		{"10.0.0.5:43210", "http://10.0.0.5:43210/healthz"},
		{"", "http://127.0.0.1:43210/healthz"},
		{"not-an-address", "http://127.0.0.1:43210/healthz"},
	}
	for _, tc := range cases {
		if got := healthcheckURL(tc.listen); got != tc.want {
			t.Fatalf("healthcheckURL(%q) = %q, want %q", tc.listen, got, tc.want)
		}
	}
}

func TestShutdownHTTPServerForcesCloseOnStuckHandler(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	started := make(chan struct{})
	handlerDone := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(handlerDone)
	})}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	go func() {
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get("http://" + ln.Addr().String() + "/slow")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}

	done := make(chan struct{})
	go func() {
		shutdownHTTPServer(srv, 50*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdownHTTPServer hung on stuck handler")
	}

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("Serve returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not exit after forced shutdown")
	}

	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stuck handler context was not canceled after forced close")
	}
}
