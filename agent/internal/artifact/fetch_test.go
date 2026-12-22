package artifact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
)

func TestRejectAmbiguousArtifactResponse(t *testing.T) {
	for _, kind := range []string{"duplicate-tag", "duplicate-encoding", "duplicate-range", "unexpected-range", "transformed", "missing-body", "nil-response"} {
		t.Run(kind, func(t *testing.T) {
			m := sampleManifest()
			start := 7
			if kind == "unexpected-range" {
				start = 0
			}
			dir, f := staging(t, sample[:start])
			err := ReceiveFrom(t.Context(), f, m, func(ctx context.Context, h http.Header) (*http.Response, error) {
				if kind == "nil-response" {
					return nil, nil
				}
				resp := &http.Response{StatusCode: http.StatusPartialContent, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(sample[start:])), ContentLength: m.Length - int64(start)}
				resp.Header.Set("ETag", h.Get("If-Match"))
				resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, m.Length-1, m.Length))
				switch kind {
				case "duplicate-tag":
					resp.Header.Add("ETag", h.Get("If-Match"))
				case "duplicate-encoding":
					resp.Header.Set("Content-Encoding", "identity")
					resp.Header.Add("Content-Encoding", "gzip")
				case "duplicate-range":
					resp.Header.Add("Content-Range", resp.Header.Get("Content-Range"))
				case "unexpected-range":
					resp.StatusCode = http.StatusOK
				case "transformed":
					resp.Uncompressed = true
				case "missing-body":
					resp.Body = nil
				}
				return resp, nil
			})
			if err == nil {
				t.Fatal("accepted an ambiguous response")
			}
			onlyStaging(t, dir, sample[:start])
		})
	}
}

func TestReceiveStreamResumesAtLocalOffset(t *testing.T) {
	for _, why := range []string{"complete", "partial", "short", "invalid", "nil", "cancelled"} {
		t.Run(why, func(t *testing.T) {
			prefix := 7
			if why == "complete" {
				prefix = len(sample)
			}
			dir, f := staging(t, sample[:prefix])
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			open := func(start int64) (io.Reader, error) {
				calls++
				if start != int64(prefix) {
					t.Fatal("invalid resume offset")
				}
				body := bytes.NewReader(sample[prefix:])
				switch why {
				case "short":
					return io.LimitReader(body, 1), nil
				case "invalid":
					return bytes.NewReader(make([]byte, len(sample)-prefix)), nil
				case "nil":
					return nil, nil
				case "cancelled":
					return cancelReader{cancel, body}, nil
				}
				return body, nil
			}
			err := ReceiveStream(ctx, f, sampleManifest(), open)
			if (why == "complete") != (calls == 0) || calls > 1 {
				t.Fatal("unexpected fetch count")
			}
			switch why {
			case "partial", "complete":
				if err != nil {
					t.Fatal(err)
				}
				onlyStaging(t, dir, sample)
			case "invalid":
				if err == nil {
					t.Fatal("invalid stream accepted")
				}
				onlyStaging(t, dir, nil)
			case "short":
				if err == nil {
					t.Fatal("short stream accepted")
				}
				onlyStaging(t, dir, sample[:prefix+1])
			default:
				if err == nil {
					t.Fatal("missing or cancelled stream accepted")
				}
				onlyStaging(t, dir, sample[:prefix])
			}
			cancel()
			if !errors.Is(ReceiveStream(ctx, f, sampleManifest(), nil), context.Canceled) {
				t.Fatal("lost cancellation")
			}
		})
	}
}

type cancelReader struct {
	cancel context.CancelFunc
	body   io.Reader
}

func (r cancelReader) Read(b []byte) (int, error) {
	n, err := r.body.Read(b)
	r.cancel()
	return n, err
}

func TestCancelledArtifactPreservesPrefix(t *testing.T) {
	m := sampleManifest()
	dir, f := staging(t, sample[:7])
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := ReceiveFrom(ctx, f, m, func(ctx context.Context, h http.Header) (*http.Response, error) {
		resp := &http.Response{StatusCode: http.StatusPartialContent, Header: http.Header{}, ContentLength: m.Length - 7,
			Body: io.NopCloser(cancelReader{cancel, bytes.NewReader(sample[7:])})}
		resp.Header.Set("ETag", h.Get("If-Match"))
		resp.Header.Set("Content-Range", fmt.Sprintf("bytes 7-%d/%d", m.Length-1, m.Length))
		return resp, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	onlyStaging(t, dir, sample[:7])
	if _, err := Section(ctx, f, m.Length).Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled verification still reading")
	}
	if err := ReceiveFrom(ctx, f, m, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled before transfer")
	}
}
