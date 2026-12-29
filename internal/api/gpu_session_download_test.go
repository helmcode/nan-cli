package api

import (
	"bytes"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGPUSessionSnapshotParts(t *testing.T) {
	const rental = "7c20d5b9-4add-4716-834b-eaab7f39a908"
	digest := strings.Repeat("a", 64)
	prefix := "/api/gpu/machines/sessions/" + rental + "/snapshot/" + digest + "/parts/"
	c := New("session", WithClock(time.Now, func(time.Duration) <-chan time.Time { return time.After(0) }))
	var calls []string
	first := strings.Repeat("a", GPUChunkSize)
	c.http.Transport = partTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Path)
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Accept") != "application/octet-stream" {
			t.Fatal("request headers")
		}
		switch len(calls) {
		case 1:
			return partReply(200, first), nil
		case 2:
			return partReply(503, ""), nil
		case 3:
			return partReply(200, "bad"), nil
		case 4:
			return partReply(200, "done"), nil
		}
		return partReply(404, ""), nil
	})
	var dst bytes.Buffer
	if err := c.GPUSessionSnapshot(t.Context(), rental, digest, int64(len(first)+4), &dst); err != nil || dst.String() != first+"done" || !slices.Equal(calls, []string{prefix + "0", prefix + "1", prefix + "1", prefix + "1"}) {
		t.Fatal(err, dst.Len(), calls)
	}
	dst.Reset()
	if err := c.GPUSessionSnapshot(t.Context(), rental, digest, 100, &dst); err == nil || !strings.Contains(err.Error(), "session snapshot") || len(calls) != 5 || dst.Len() != 0 {
		t.Fatal(err, calls)
	}
	for _, test := range []struct {
		digest string
		size   int64
	}{{digest, 0}, {digest, 128<<20 + 1}, {"../", 123}, {strings.Repeat("z", 64), 123}} {
		if err := c.GPUSessionSnapshot(t.Context(), rental, test.digest, test.size, &dst); !errors.Is(err, ErrInvalidGPUResponse) || len(calls) != 5 {
			t.Fatal(err, calls)
		}
	}
}
