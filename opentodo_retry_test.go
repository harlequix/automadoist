package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type scriptedReply struct {
	status     int
	retryAfter string
}

type scriptedServer struct {
	mu      sync.Mutex
	replies []scriptedReply
	bodies  []string
}

func (s *scriptedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	s.bodies = append(s.bodies, string(raw))
	reply := scriptedReply{status: http.StatusOK}
	if n := len(s.bodies); n <= len(s.replies) {
		reply = s.replies[n-1]
	}
	if reply.retryAfter != "" {
		w.Header().Set("Retry-After", reply.retryAfter)
	}
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(`{}`))
}

func newScriptedClient(t *testing.T, replies ...scriptedReply) (*scriptedServer, *otClient, *[]time.Duration) {
	s := &scriptedServer{replies: replies}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := newOTClient(srv.URL, "secret")
	slept := &[]time.Duration{}
	c.sleep = func(d time.Duration) { *slept = append(*slept, d) }
	return s, c, slept
}

func TestDoWaitsForRetryAfterOnRateLimitAndResendsTheBody(t *testing.T) {
	s, c, slept := newScriptedClient(t, scriptedReply{status: http.StatusTooManyRequests, retryAfter: "7"})

	if err := c.do(http.MethodPost, "tasks", map[string]any{"title": "x"}, nil); err != nil {
		t.Fatalf("do() = %v, want success on the second attempt", err)
	}
	if want := []string{`{"title":"x"}`, `{"title":"x"}`}; !reflect.DeepEqual(s.bodies, want) {
		t.Errorf("request bodies = %q, want %q", s.bodies, want)
	}
	if want := []time.Duration{7 * time.Second}; !reflect.DeepEqual(*slept, want) {
		t.Errorf("slept %v, want %v", *slept, want)
	}
}

func TestDoBacksOffOnGatewayErrors(t *testing.T) {
	s, c, slept := newScriptedClient(t,
		scriptedReply{status: http.StatusServiceUnavailable},
		scriptedReply{status: http.StatusBadGateway})

	if err := c.do(http.MethodPatch, "tasks/t1", map[string]any{"priority": 1}, nil); err != nil {
		t.Fatalf("do() = %v, want success on the third attempt", err)
	}
	if len(s.bodies) != 3 {
		t.Errorf("%d requests, want 3", len(s.bodies))
	}
	if want := []time.Duration{time.Second, 2 * time.Second}; !reflect.DeepEqual(*slept, want) {
		t.Errorf("slept %v, want %v", *slept, want)
	}
}

func TestDoGivesUpAfterThreeAttempts(t *testing.T) {
	s, c, _ := newScriptedClient(t,
		scriptedReply{status: http.StatusGatewayTimeout},
		scriptedReply{status: http.StatusGatewayTimeout},
		scriptedReply{status: http.StatusGatewayTimeout},
		scriptedReply{status: http.StatusGatewayTimeout})

	err := c.do(http.MethodGet, "tasks", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "504") {
		t.Fatalf("do() = %v, want the 504 error", err)
	}
	if len(s.bodies) != 3 {
		t.Errorf("%d requests, want 3", len(s.bodies))
	}
}

func TestDoDoesNotRetry(t *testing.T) {
	cases := []struct {
		name   string
		method string
		reply  scriptedReply
	}{
		{"a client error", http.MethodPatch, scriptedReply{status: http.StatusNotFound}},
		{"a create that may have been applied", http.MethodPost, scriptedReply{status: http.StatusBadGateway}},
		{"a rate limit that lasts too long", http.MethodPatch, scriptedReply{status: http.StatusTooManyRequests, retryAfter: "3600"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, c, slept := newScriptedClient(t, tc.reply)
			if err := c.do(tc.method, "tasks/t1", map[string]any{"a": 1}, nil); err == nil {
				t.Fatal("do() = nil, want the error")
			}
			if len(s.bodies) != 1 || len(*slept) != 0 {
				t.Errorf("%d requests and %d waits, want 1 and 0", len(s.bodies), len(*slept))
			}
		})
	}
}

type failOnce struct {
	failed bool
	next   http.RoundTripper
}

func (f *failOnce) RoundTrip(r *http.Request) (*http.Response, error) {
	if !f.failed {
		f.failed = true
		return nil, errors.New("connection reset")
	}
	return f.next.RoundTrip(r)
}

func TestDoRetriesAFailedConnection(t *testing.T) {
	s, c, slept := newScriptedClient(t)
	c.http = &http.Client{Transport: &failOnce{next: http.DefaultTransport}}

	if err := c.do(http.MethodPatch, "tasks/t1", map[string]any{"priority": 1}, nil); err != nil {
		t.Fatalf("do() = %v, want success on the second attempt", err)
	}
	if len(s.bodies) != 1 || len(*slept) != 1 {
		t.Errorf("%d requests reached the server and %d waits, want 1 and 1", len(s.bodies), len(*slept))
	}
}
