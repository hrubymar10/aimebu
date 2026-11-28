package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"sync"
)

// openJournalForTest is OpenJournal for tests. Every fresh journal pays the
// schema DDL and its fsyncs (synchronous=FULL) on its first statements, which
// under -race costs about a second per open and dominated the package's total
// test time (368 tests, most opening one). The first call in a test binary
// builds a blank journal once; every later fresh path is seeded from that
// template file before OpenJournal opens it, so the DDL statements are no-ops
// and only the one journal_meta insert is written. The copy happens only when
// the target file does not exist yet: a journal that exists (one reopened in
// a test, or one a test pre-seeds with rows to migrate) is opened as it
// stands, exactly as OpenJournal does.
func openJournalForTest(ctx context.Context, path string) (*Journal, error) {
	journalTemplateOnce.Do(buildJournalTemplate)
	if journalTemplateFile != "" {
		if _, err := os.Stat(path); err != nil {
			data, err := os.ReadFile(journalTemplateFile)
			if err == nil {
				// A fresh path: seed the schema. An error here (the template
				// could not be read) falls through to the ordinary open.
				if os.WriteFile(path, data, 0600) == nil {
					_ = os.Chmod(path, 0600)
				}
			}
		}
	}
	return OpenJournal(ctx, path)
}

var (
	journalTemplateOnce sync.Once
	journalTemplateFile string
)

func buildJournalTemplate() {
	dir, err := os.MkdirTemp("", "aimebu-journal-template-")
	if err != nil {
		return // tests fall back to the ordinary open
	}
	path := filepath.Join(dir, "template.sqlite")
	j, err := OpenJournal(context.Background(), path)
	if err != nil {
		return
	}
	// journal_meta stays empty in the template, so OpenJournal's
	// INSERT OR IGNORE writes a fresh random journal_id for every seeded
	// journal: two journals of one test never share an identity.
	if _, err := j.db.Exec(`DELETE FROM journal_meta`); err != nil {
		j.Close()
		return
	}
	if _, err := j.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		j.Close()
		return
	}
	if err := j.Close(); err != nil {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	journalTemplateFile = path
}
