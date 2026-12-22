// Package artifact validates immutable workload transfer bytes. A transaction
// supplies the authenticated peer transport and owns its private staging file.
package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
)

type Manifest struct {
	Length int64  `json:"length"`
	SHA256 string `json:"sha256"`
}

func (m Manifest) valid() bool {
	if len(m.SHA256) != 2*sha256.Size {
		return false
	}
	d, err := hex.DecodeString(m.SHA256)
	return err == nil && len(d) == sha256.Size && strings.ToLower(m.SHA256) == m.SHA256 && m.Length > 0
}
func Verify(f *os.File, m Manifest) error {
	return verify(context.Background(), f, m)
}

type diskReader struct {
	ctx  context.Context
	file *os.File
}

func (r diskReader) ReadAt(b []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.ReadAt(b, off)
}

// Section gives the transport only a bounded reader, never a native path.
// The caller owns the descriptor for the lifetime of the transfer.
func Section(ctx context.Context, f *os.File, size int64) *io.SectionReader {
	return io.NewSectionReader(diskReader{ctx, f}, 0, size)
}

type bodyReader struct {
	ctx  context.Context
	body io.Reader
}

func (r bodyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.body.Read(p)
	if stopped := r.ctx.Err(); stopped != nil {
		return 0, stopped
	}
	return n, err
}

func verify(ctx context.Context, f *os.File, m Manifest) error {
	if !m.valid() {
		return errors.New("invalid artifact manifest")
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() != m.Length {
		return errors.New("artifact length or file type mismatch")
	}
	h := sha256.New()
	n, err := io.Copy(h, Section(ctx, f, m.Length))
	if err != nil {
		return err
	}
	if n != m.Length || hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
		return errors.New("artifact checksum mismatch")
	}
	return nil
}

// Receive resumes only with the strong validator named in the grant. The caller
// holds the task lock and supplies a client limited to the authenticated source.
// Data stays in staging until length, digest and fsync all succeed.
func Receive(ctx context.Context, client *http.Client, endpoint string, f *os.File, m Manifest) error {
	return ReceiveFrom(ctx, f, m, func(ctx context.Context, headers http.Header) (*http.Response, error) {
		if client == nil {
			return nil, errors.New("missing artifact client")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header = headers
		restricted := *client
		restricted.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return restricted.Do(req)
	})
}

// ReceiveFrom lets a trusted caller supply the authenticated, non-redirecting
// fetch for a fixed object. No peer address, path or credential comes from
// the manifest. Only this function has access to the staging descriptor.
func ReceiveFrom(ctx context.Context, f *os.File, m Manifest, fetch func(context.Context, http.Header) (*http.Response, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if fetch == nil {
		return errors.New("missing artifact transport or file")
	}
	var response *http.Response
	defer func() {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
	}()
	return ReceiveStream(ctx, f, m, func(start int64) (io.Reader, error) {
		headers := make(http.Header)
		tag := strconv.Quote(m.SHA256)
		headers.Set("If-Match", tag)
		headers.Set("Accept-Encoding", "identity")
		if start > 0 {
			headers.Set("Range", fmt.Sprintf("bytes=%d-", start))
		}
		resp, err := fetch(ctx, headers)
		response = resp
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Body == nil {
			return nil, errors.New("missing artifact response")
		}
		if len(resp.Header.Values("ETag")) != 1 || resp.Header.Get("ETag") != tag ||
			len(resp.Header.Values("Content-Encoding")) > 1 || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") ||
			resp.Uncompressed {
			return nil, errors.New("unexpected artifact representation")
		}
		if resp.ContentLength != m.Length-start {
			return nil, errors.New("unexpected response length")
		}
		if start == 0 {
			if len(resp.Header.Values("Content-Range")) != 0 {
				return nil, errors.New("unexpected range on a complete artifact")
			}
			if resp.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("the source server answered the request for this move's archive with HTTP status %d instead of the archive. Choose Resume interrupted move (Manage → Moves) on the source to try again", resp.StatusCode)
			}
		} else if resp.StatusCode != http.StatusPartialContent || len(resp.Header.Values("Content-Range")) != 1 || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, m.Length-1, m.Length) {
			return nil, fmt.Errorf("the source server did not send the rest of this move's archive from byte %d as asked (HTTP status %d); the part received so far is kept. Choose Resume interrupted move (Manage → Moves) on the source to try again", start, resp.StatusCode)
		}
		return resp.Body, nil
	})
}

// ReceiveStream resumes one authenticated object. The caller binds the
// stream to the manifest, serves exactly the suffix requested and owns
// its lifetime. The receiver chooses the offset and checks all bytes
// including the previous prefix before syncing the file.
func ReceiveStream(ctx context.Context, f *os.File, m Manifest, open func(int64) (io.Reader, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f == nil || open == nil {
		return errors.New("missing artifact transport or file")
	}
	if !m.valid() {
		return errors.New("invalid artifact manifest")
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	start := st.Size()
	if !st.Mode().IsRegular() || start > m.Length {
		return errors.New("unexpected staging file")
	}
	if start < m.Length {
		body, err := open(start)
		if err != nil {
			return err
		}
		if body == nil {
			return errors.New("missing artifact stream")
		}
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.CopyN(f, bodyReader{ctx, body}, m.Length-start); err != nil {
			return err
		}
	}
	if err := verify(ctx, f, m); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if truncateErr := f.Truncate(0); truncateErr != nil {
			return errors.Join(err, truncateErr)
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.Sync()
}
