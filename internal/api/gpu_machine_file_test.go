package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

type partTransport func(*http.Request) (*http.Response, error)

func (f partTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func partReply(status int, content string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/octet-stream"}}, Body: io.NopCloser(strings.NewReader(content))}
}

func TestGPUMachineFileRetriesOnlyPartialBlock(t *testing.T) {
	var calls []string
	var waits []time.Duration
	c := New("session", WithClock(time.Now, func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		return time.After(0)
	}))
	first := strings.Repeat("a", GPUChunkSize)
	c.http.Transport = partTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer session" {
			t.Fatal("unexpected request")
		}
		deadline, ok := r.Context().Deadline()
		if left := time.Until(deadline); !ok || left > 120*time.Second || left < 119*time.Second {
			t.Errorf("part timeout = %v", left)
		}
		calls = append(calls, r.URL.Path)
		switch len(calls) {
		case 1:
			return partReply(200, first), nil
		case 2:
			return partReply(200, "bad"), nil
		case 3:
			return nil, context.DeadlineExceeded
		}
		return partReply(200, "done"), nil
	})
	var dst bytes.Buffer
	err := c.GPUMachineFile(t.Context(), "machine", "snapshot", int64(len(first)+4), &dst)
	if err != nil || dst.String() != first+"done" {
		t.Fatalf("downloaded %d bytes: %v", dst.Len(), err)
	}
	const prefix = "/api/gpu/machines/machine/files/snapshot/parts/"
	if !slices.Equal(calls, []string{prefix + "0", prefix + "1", prefix + "1", prefix + "1"}) || !slices.Equal(waits, []time.Duration{time.Second, 2 * time.Second}) {
		t.Fatalf("calls %v waits %v", calls, waits)
	}
	if c.http.Timeout != requestTimeout {
		t.Fatal("shared client timeout changed")
	}
}

func TestGPUMachineFileBoundedRetries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		attempts int
	}{
		{"rate limited", 429, "", 3},
		{"outage", 503, "", 3},
		{"short", 200, "a", 3},
		{"broken trailer", 200, "ab", 3},
		{"oversized", 200, "abc", 1},
		{"wrong media", 200, "ab", 1},
		{"expired", 404, "", 1},
		{"gone", 410, "", 1},
		{"session", 401, "", 1},
		{"forbidden", 403, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := New("session", WithClock(time.Now, func(time.Duration) <-chan time.Time { return time.After(0) }))
			c.http.Transport = partTransport(func(*http.Request) (*http.Response, error) {
				calls++
				r := partReply(tc.status, tc.body)
				if tc.name == "broken trailer" {
					r.Body = io.NopCloser(io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(io.ErrUnexpectedEOF)))
				}
				if tc.name == "wrong media" {
					r.Header.Set("Content-Type", "text/html")
				}
				return r, nil
			})
			var dst bytes.Buffer
			err := c.GPUMachineFile(t.Context(), "m", "f", 2, &dst)
			if err == nil || calls != tc.attempts || dst.Len() != 0 {
				t.Fatalf("calls %d, bytes %d, error %v", calls, dst.Len(), err)
			}
			if (tc.status == 404 || tc.status == 410) && !strings.Contains(err.Error(), "expired") {
				t.Fatalf("missing expiry hint: %v", err)
			}
			if tc.status == 401 && !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("auth: %v", err)
			}
		})
	}
}

type interruptedWriter struct{ calls int }

func (w *interruptedWriter) Write([]byte) (int, error) { w.calls++; return 1, io.ErrUnexpectedEOF }

func TestGPUMachineFileNeverRetriesWriter(t *testing.T) {
	c := New("session")
	calls := 0
	c.http.Transport = partTransport(func(*http.Request) (*http.Response, error) { calls++; return partReply(200, "ab"), nil })
	dst := new(interruptedWriter)
	err := c.GPUMachineFile(t.Context(), "m", "f", 2, dst)
	if !errors.Is(err, io.ErrUnexpectedEOF) || calls != 1 || dst.calls != 1 {
		t.Fatalf("calls %d, writes %d, error %v", calls, dst.calls, err)
	}
}

func TestGPUMachineFileCancelBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := New("session", WithClock(time.Now, func(time.Duration) <-chan time.Time { cancel(); return nil }))
	calls := 0
	c.http.Transport = partTransport(func(*http.Request) (*http.Response, error) { calls++; return partReply(503, ""), nil })
	if err := c.GPUMachineFile(ctx, "m", "f", 2, io.Discard); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls %d, error %v", calls, err)
	}
}

func TestGPUMachineFileHTTP2Reset(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Method != http.MethodGet || r.URL.Path != "/api/gpu/machines/m/files/f/parts/0" {
			t.Errorf("unexpected request: %s %s %s", r.Proto, r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, "bad")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, "done")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	c := New("session", WithBaseURL(srv.URL), WithClock(time.Now, func(time.Duration) <-chan time.Time { return time.After(0) }))
	c.http.Transport = srv.Client().Transport
	var dst bytes.Buffer
	err := c.GPUMachineFile(t.Context(), "m", "f", 4, &dst)
	if err != nil || calls.Load() != 2 || dst.String() != "done" {
		t.Fatalf("calls %d, output %q, error %v", calls.Load(), dst.String(), err)
	}
}

func TestGPUMachineFileRetryAfter(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		header string
		delay  time.Duration
	}{
		{"3", 3 * time.Second},
		{now.Add(8 * time.Second).Format(http.TimeFormat), 8 * time.Second},
		{"invalid", time.Second},
		{"9999999999", 0},
	} {
		t.Run(tc.header, func(t *testing.T) {
			var waits []time.Duration
			c := New("session", WithClock(func() time.Time { return now }, func(d time.Duration) <-chan time.Time {
				waits = append(waits, d)
				return time.After(0)
			}))
			calls := 0
			c.http.Transport = partTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					r := partReply(429, "")
					r.Header.Set("Retry-After", tc.header)
					return r, nil
				}
				return partReply(200, "done"), nil
			})
			err := c.GPUMachineFile(t.Context(), "m", "f", 4, io.Discard)
			if tc.delay == 0 {
				if err == nil || calls != 1 || len(waits) != 0 {
					t.Fatalf("unbounded wait or early retry: %v, %d, %v", err, calls, waits)
				}
			} else if err != nil || calls != 2 || !slices.Equal(waits, []time.Duration{tc.delay}) {
				t.Fatalf("calls %d, waits %v, error %v", calls, waits, err)
			}
		})
	}
}

func TestGPUMachineFileLargeBound(t *testing.T) {
	c := New("session")
	calls := 0
	c.http.Transport = partTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if !strings.HasSuffix(r.URL.Path, "/parts/0") {
			t.Errorf("path %s", r.URL.Path)
		}
		return partReply(http.StatusNotFound, ""), nil
	})
	if err := c.GPUMachineFile(t.Context(), "m", "f", 4<<30+1, io.Discard); !errors.Is(err, ErrInvalidGPUResponse) || calls != 0 {
		t.Errorf("oversize: %v, %d calls", err, calls)
	}
	if err := c.GPUMachineFile(t.Context(), "m", "f", 4<<30, io.Discard); err == nil || calls != 1 {
		t.Errorf("4 GiB: %v, %d calls", err, calls)
	}
}

func TestGPUMachineVolumeLastPart(t *testing.T) {
	const size int64 = 64 << 30
	c := New("session")
	calls := 0
	c.http.Transport = partTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/api/gpu/machines/volumes/test/parts/8191" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer session" {
			t.Fatalf("last part request %s %s", r.Method, r.URL.Path)
		}
		return partReply(http.StatusOK, strings.Repeat("x", GPUChunkSize)), nil
	})
	for _, test := range []struct{ n, offset int64 }{{size + 1, 0}, {size, 1}, {size, size}, {0, 0}, {size, -GPUChunkSize}} {
		if err := c.GPUMachineVolume(t.Context(), "test", test.n, test.offset, io.Discard); !errors.Is(err, ErrInvalidGPUResponse) || calls != 0 {
			t.Errorf("%+v: %v, %d calls", test, err, calls)
		}
	}
	if err := c.GPUMachineVolume(t.Context(), "test", size, size-GPUChunkSize, io.Discard); err != nil || calls != 1 {
		t.Fatalf("last part: %v, %d calls", err, calls)
	}
}

func TestGPUMachineVolumeRetriesOnlyPUT(t *testing.T) {
	for _, test := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPut, "/machines/volumes/test/parts/0", 3},
		{http.MethodPost, "/machines/volumes", 1},
		{http.MethodDelete, "/machines/volumes/test", 1},
		{http.MethodPost, "/machines/volumes/test/finish", 1},
	} {
		c := New("session", WithClock(time.Now, func(time.Duration) <-chan time.Time { return time.After(0) }))
		calls := 0
		c.http.Transport = partTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			b, e := io.ReadAll(r.Body)
			if e != nil || string(b) != "same" {
				t.Fatal("request changed")
			}
			if r.Method == http.MethodPut {
				deadline, ok := r.Context().Deadline()
				if left := time.Until(deadline); !ok || left > 55*time.Second || left < 54*time.Second {
					t.Errorf("part timeout = %v", left)
				}
			}
			return partReply(http.StatusServiceUnavailable, ""), nil
		})
		var out struct{}
		if err := c.GPU(t.Context(), test.method, test.path, []byte("same"), &out); err == nil || calls != test.want {
			t.Fatalf("%s %s: %v, %d calls", test.method, test.path, err, calls)
		}
	}
}

func TestGPUMachineStageRetries(t *testing.T) {
	const path = "/machines/volumes/test/projects/destination/parts/511"
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPut, path, 3},
		{http.MethodPost, path, 1},
		{http.MethodPut, "/machines/volumes/test/parts/0", 1},
		{http.MethodPut, "/machines/volumes/test/projects/destination/finish", 1},
	} {
		c := New("session", WithClock(time.Now, func(time.Duration) <-chan time.Time { return time.After(0) }))
		calls := 0
		c.http.Transport = partTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != tc.method || r.URL.Path != "/api/gpu"+tc.path || r.ContentLength != 0 || r.Body != nil || r.Header.Get("Content-Type") != "" {
				t.Fatal("expected an identical empty request")
			}
			return partReply(http.StatusServiceUnavailable, ""), nil
		})
		if err := c.GPU(t.Context(), tc.method, tc.path, nil, nil); err == nil || calls != tc.want {
			t.Fatalf("%s %s: %v, %d calls", tc.method, tc.path, err, calls)
		}
	}
	reply := partReply(http.StatusBadRequest, `{"error":"invalid_part"}`)
	defer func() { _ = reply.Body.Close() }()
	if err := gpuError(reply, http.MethodPut, path); !strings.Contains(err.Error(), "project") || !strings.Contains(err.Error(), "credentials") || !strings.Contains(err.Error(), "paths") || strings.Contains(err.Error(), "volume get") {
		t.Errorf("expected a project staging error, got %v", err)
	}
}
