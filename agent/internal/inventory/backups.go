package inventory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
)

// BackupList is an in-memory comparison for one LXC review. Never put a
// filename, date, size or the comparison hash in a task or peer message.
// An empty array can also mean MOS could not read its storage.
type BackupList struct {
	count    int
	revision [32]byte
}

func (BackupList) String() string     { return "[private MOS backup comparison]" }
func (b BackupList) GoString() string { return b.String() }

// Listed reports only how many entries MOS returned, never completeness.
func (b BackupList) Listed() (int, bool) { return b.count, b.revision != ([32]byte{}) }

const backupListLimit = 512 << 10

// LXCBackups makes one bounded request to the local server using the
// current unlock. No directory scan or global list of other workloads.
func (a *Adapter) LXCBackups(ctx context.Context, name string) BackupList {
	if a == nil || ctx.Err() != nil || !workloadName.MatchString(name) {
		return BackupList{}
	}
	a.mu.RLock()
	token, revision := a.token, a.revision
	a.mu.RUnlock()
	if revision == 0 || a.AccessRevision() != revision || a.validateCredential(token) != nil {
		return BackupList{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/lxc/containers/"+name+"/backups", nil)
	if err != nil {
		return BackupList{}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return BackupList{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > backupListLimit {
		return BackupList{}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, backupListLimit+1))
	if err != nil {
		return BackupList{}
	}
	list := parseBackupList(raw)
	if ctx.Err() != nil || a.AccessRevision() != revision {
		return BackupList{}
	}
	return list
}

func parseBackupList(raw []byte) BackupList {
	if len(raw) > backupListLimit || !jsoncheck.UniqueKeys(raw) {
		return BackupList{}
	}
	var rows []struct {
		Filename string `json:"filename"`
		Size     *int64 `json:"size"`
		Created  string `json:"created"`
	}
	if json.Unmarshal(raw, &rows) != nil || rows == nil || len(rows) > 1024 {
		return BackupList{}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Filename < rows[j].Filename })
	for i, row := range rows {
		name := row.Filename
		if len(name) > 255 || !strings.HasSuffix(name, ".tar.xz") || len(name) <= len(".tar.xz") ||
			strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
			i > 0 && name == rows[i-1].Filename || row.Size == nil || *row.Size < 0 || len(row.Created) > 40 {
			return BackupList{}
		}
		if _, err := time.Parse(time.RFC3339Nano, row.Created); err != nil {
			return BackupList{}
		}
	}
	// MOS sorts by time. Ignore changes in display units and tie ordering.
	canonical, err := json.Marshal(rows)
	if err != nil {
		return BackupList{}
	}
	return BackupList{len(rows), sha256.Sum256(canonical)}
}
