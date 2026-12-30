package ccsessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFolderNameMatchesClaude checks the directory name Claude writes a transcript under, against samples taken from Claude itself (version
// 2.1.358, run with no login in temporary homes): each entry is a working folder and the name of the projects directory Claude created for
// it. The samples cover the dashed spelling at and around the shortening limit (200, 201 characters), a folder with an accented character,
// and folders with characters outside the basic plane, which count as two units and are cut on a unit, not a character, boundary.
func TestFolderNameMatchesClaude(t *testing.T) {
	t.Parallel()
	accent := "\u00e9"    // one unit in UTF-16
	emoji := "\U0001F600" // two units in UTF-16
	pair := emoji + emoji // one directory component of two characters outside the basic plane
	cases := []struct {
		cwd  string
		want string
	}{
		// At and around the limit: 200 units keep the dashed spelling, 201 are shortened with a hash.
		{"/tmp/amos-pin3-probe/w/" + strings.Repeat("a", 177), "-tmp-amos-pin3-probe-w-" + strings.Repeat("a", 177)},
		{"/tmp/amos-pin3-probe/w/" + strings.Repeat("a", 178), "-tmp-amos-pin3-probe-w-" + strings.Repeat("a", 177) + "-lqgn4g"},
		// Two hashed samples of one machine with the same first 200 units and different hashes: the hash sees the whole folder.
		{"/tmp/amos-pin3-probe/w/" + strings.Repeat("a", 242), "-tmp-amos-pin3-probe-w-" + strings.Repeat("a", 177) + "-pnasr4"},
		// An accented folder: one unit per character, and the hash is taken over the folder as it is spelled, not over the dashed one.
		{"/tmp/amos-pin3-probe4/w/" + strings.Repeat(accent, 10) + strings.Repeat("a", 185),
			"-tmp-amos-pin3-probe4-w-" + strings.Repeat("-", 10) + strings.Repeat("a", 166) + "-a4781j"},
		// Characters outside the basic plane: two units each, so a shortened name keeps a dash per unit and can end mid-character.
		{"/tmp/amos-pin3-probe4/w/" + strings.Repeat(emoji, 20) + strings.Repeat("a", 170),
			"-tmp-amos-pin3-probe4-w-" + strings.Repeat("-", 40) + strings.Repeat("a", 136) + "-hcjmze"},
		// A folder whose dashed spelling is short in characters but long in units (45 components of two such characters, 44 separators)
		// is still shortened: 159 characters, 249 units, and the kept part starts like the folder, with a dash per unit after it.
		{"/tmp/amos-pin3-probe5/w2/" + strings.Join(repeat(pair, 45), "/"), "-tmp-amos-pin3-probe5-w2-" + strings.Repeat("-", 175) + "-8i9u9j"},
	}
	for _, c := range cases {
		if got := FolderName(c.cwd); got != c.want {
			t.Errorf("FolderName of a %d-unit folder = %q, want %q", len([]rune(c.cwd)), got, c.want)
		}
	}
}

func repeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// A transcript saved under a long folder is found both under the shortened name Claude writes today and under the whole dashed spelling a
// version without the shortening left behind.
func TestScanFindsLongFolderSessionsUnderBothNames(t *testing.T) {
	t.Parallel()
	cfg := t.TempDir()
	folder := "/work/" + strings.Repeat("a", 240)
	hashed := FolderName(folder)
	plain := FolderNamePlain(folder)
	if hashed == plain || hashed == folder {
		t.Fatal("a folder this long should be shortened")
	}
	idNew := "33333333-3333-4333-8333-333333333333"
	transcriptIn(t, cfg, hashed, folder, idNew)
	idOld := "44444444-4444-4444-8444-444444444444"
	transcriptIn(t, cfg, plain, folder, idOld)
	result, err := Scan(cfg, folder)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, s := range result.Sessions {
		ids[s.ID] = true
	}
	if len(result.Sessions) != 2 || !ids[idNew] || !ids[idOld] {
		t.Fatalf("the scan should find the session under both names, found %+v", result.Sessions)
	}
}

// Copy puts the copy where Claude looks for it when the target folder is long enough to be shortened; without the rule the copy landed in
// a directory the resumed Claude never reads, and the start fell back to a clean session.
func TestCopyPutsTheSessionInTheShortenedFolderOfALongTarget(t *testing.T) {
	t.Parallel()
	cfg := t.TempDir()
	folder := "/work/" + strings.Repeat("b", 240)
	original := transcript(t, cfg, "/work/proj", idA)
	want, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	to := folder + "/.aimebu/worktrees/room_c-dora"
	dir, err := Copy(cfg, idA, to)
	if err != nil || dir != filepath.Join(cfg, "projects", FolderName(to)) {
		t.Fatalf("dir=%q err=%v", dir, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, idA+".jsonl")); string(got) != string(want) {
		t.Fatal("the transcript should be copied as it is")
	}
}
