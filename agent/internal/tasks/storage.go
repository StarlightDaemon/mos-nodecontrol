package tasks

import (
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
)

const databaseName = "tasks.db"

// Check every possible SQLite companion before SQLite can recover, open
// or replace it. A surviving WAL without its database needs investigation.
// The main file sets the creation mode for SQLite's new companions.
func databaseFiles(dir *os.File, upgrade bool) (os.FileInfo, error) {
	main, err := privatefile.Inspect(dir, databaseName, upgrade)
	if err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		file, err := privatefile.Inspect(dir, databaseName+suffix, upgrade && main != nil)
		if err != nil || (main == nil && file != nil) {
			return nil, privatefile.ErrUnsafe
		}
	}
	if main != nil || !upgrade {
		return main, nil
	}
	f, err := privatefile.Append(dir, databaseName, nil)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if closeErr := f.Close(); err != nil || closeErr != nil || dir.Sync() != nil {
		return nil, privatefile.ErrUnsafe
	}
	return info, nil
}
