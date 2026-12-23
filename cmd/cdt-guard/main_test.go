package main

import "testing"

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
