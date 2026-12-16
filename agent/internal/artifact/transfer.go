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
	d, err := hex.DecodeString(m.SHA256)
	return err == nil && len(d) == sha256.Size && strings.ToLower(m.SHA256) == m.SHA256 && m.Length > 0
}
func Verify(f *os.File, m Manifest) error {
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
	n, err := io.Copy(h, io.NewSectionReader(f, 0, m.Length))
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
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		tag := strconv.Quote(m.SHA256)
		req.Header.Set("If-Match", tag)
		req.Header.Set("Accept-Encoding", "identity")
		if start > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
		}
		restricted := *client
		restricted.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := restricted.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.Header.Get("ETag") != tag || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
			return errors.New("unexpected artifact representation")
		}
		if resp.ContentLength != m.Length-start {
			return errors.New("unexpected response length")
		}
		if start == 0 {
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("the source server answered the request for this move's archive with HTTP status %d instead of the archive. Choose Resume interrupted move (Manage → Moves) on the source to try again", resp.StatusCode)
			}
		} else if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, m.Length-1, m.Length) {
			return fmt.Errorf("the source server did not send the rest of this move's archive from byte %d as asked (HTTP status %d); the part received so far is kept. Choose Resume interrupted move (Manage → Moves) on the source to try again", start, resp.StatusCode)
		}
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.CopyN(f, resp.Body, m.Length-start); err != nil {
			return err
		}
	}
	if err := Verify(f, m); err != nil {
		if truncateErr := f.Truncate(0); truncateErr != nil {
			return errors.Join(err, truncateErr)
		}
		return err
	}
	return f.Sync()
}
