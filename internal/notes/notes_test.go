package notes

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "notes")
	return New(dir), dir
}

func conflictOf(t *testing.T, err error) *ConflictError {
	t.Helper()
	var c *ConflictError
	if !errors.As(err, &c) {
		t.Fatalf("want a conflict, got %v", err)
	}
	return c
}

func TestValidSlugAllowList(t *testing.T) {
	for _, slug := range []string{"a", "plan", "q4-plan", "2026-12-09", strings.Repeat("a", MaxSlugLength)} {
		if !ValidSlug(slug) {
			t.Errorf("ValidSlug(%q) = false", slug)
		}
	}
	for _, slug := range []string{"", "..", ".", "../x", "a/b", `a\b`, ".hidden", "-a", "a-", "a--b", "A", "a b",
		"a.md", "a_b", "笔记", "a\x00", strings.Repeat("a", MaxSlugLength+1)} {
		if ValidSlug(slug) {
			t.Errorf("ValidSlug(%q) = true", slug)
		}
	}
}

func TestTitleAndSlugify(t *testing.T) {
	cases := map[string]string{
		"# Plan\nbody":                      "Plan",
		"intro\n\n## Second ##\n":           "Second",
		"```\n# not a title\n```\n### Real": "Real",
		"no heading":                        "fallback",
		"#hashtag only\n":                   "fallback",
		"   # Indented three spaces":        "Indented three spaces",
		"# 周计划":                             "周计划",
	}
	for content, want := range cases {
		if got := Title(content, "fallback"); got != want {
			t.Errorf("Title(%q) = %q, want %q", content, got, want)
		}
	}
	if got := Slugify("Q4 Plan: Ship *Notes*!"); got != "q4-plan-ship-notes" {
		t.Errorf("Slugify = %q", got)
	}
	if got := Slugify("周计划"); got != "" {
		t.Errorf("Slugify(Chinese) = %q", got)
	}
}

func TestCreateReadUpdateConflictRenameDelete(t *testing.T) {
	s, dir := newStore(t)
	const project = "proj_a"
	list, err := s.List(project, "")
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}
	first, err := s.Create(project, "", "", "# Weekly Plan\n\nShip notes.\n")
	if err != nil {
		t.Fatal(err)
	}
	if first.Slug != "weekly-plan" || first.Title != "Weekly Plan" || first.Version != Version(*first.Content) {
		t.Fatalf("created %+v", first)
	}
	data, err := os.ReadFile(filepath.Join(dir, project, "weekly-plan.md"))
	if err != nil || string(data) != "# Weekly Plan\n\nShip notes.\n" {
		t.Fatalf("file on disk = %q, %v", data, err)
	}
	second, err := s.Create(project, "", "", "# Weekly Plan\n")
	if err != nil || second.Slug != "weekly-plan-2" {
		t.Fatalf("second = %+v, %v", second, err)
	}
	chinese, err := s.Create(project, "", "", "# 周计划\n")
	if err != nil || chinese.Slug != "note" || chinese.Title != "周计划" {
		t.Fatalf("chinese = %+v, %v", chinese, err)
	}
	if _, err := s.Create(project, "weekly-plan", "", "x"); !errors.Is(err, ErrExists) {
		t.Fatalf("explicit duplicate: %v", err)
	}
	if _, err := s.Create(project, "../escape", "", "x"); !errors.Is(err, ErrInvalidSlug) {
		t.Fatalf("traversal slug: %v", err)
	}

	updated, err := s.Update(project, "weekly-plan", "# Weekly Plan\n\nv2\n", first.Version, false)
	if err != nil || updated.Version == first.Version {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	c := conflictOf(t, func() error { _, err := s.Update(project, "weekly-plan", "stale", first.Version, false); return err }())
	if c.Current == nil || *c.Current.Content != "# Weekly Plan\n\nv2\n" {
		t.Fatalf("conflict current = %+v", c.Current)
	}
	forced, err := s.Update(project, "weekly-plan", "forced", first.Version, true)
	if err != nil || *forced.Content != "forced" {
		t.Fatalf("forced = %+v, %v", forced, err)
	}

	if _, err := s.Rename(project, "weekly-plan", "weekly-plan-2", ""); !errors.Is(err, ErrExists) {
		t.Fatalf("rename onto existing: %v", err)
	}
	if got, _ := s.Get(project, "weekly-plan-2"); got == nil || *got.Content != "# Weekly Plan\n" {
		t.Fatal("rename overwrote the destination")
	}
	if _, err := s.Rename(project, "weekly-plan", "Bad Name", ""); !errors.Is(err, ErrInvalidSlug) {
		t.Fatalf("invalid rename: %v", err)
	}
	renamed, err := s.Rename(project, "weekly-plan", "archive", forced.Version)
	if err != nil || renamed.Slug != "archive" || *renamed.Content != "forced" {
		t.Fatalf("renamed = %+v, %v", renamed, err)
	}
	if _, err := s.Get(project, "weekly-plan"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old slug after rename: %v", err)
	}
	conflictOf(t, s.Delete(project, "archive", "stale-version"))
	if err := s.Delete(project, "archive", renamed.Version); err != nil {
		t.Fatal(err)
	}
	c = conflictOf(t, func() error { _, err := s.Update(project, "archive", "late save", renamed.Version, false); return err }())
	if c.Current != nil {
		t.Fatal("deleted note conflict should have no current note")
	}
	if err := s.Delete(project, "archive", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestListSortsAndSearches(t *testing.T) {
	s, dir := newStore(t)
	const project = "proj_b"
	for _, content := range []string{"# Alpha\nred apples", "# Beta\ngreen pears", "# Gamma\nRED wine"} {
		if _, err := s.Create(project, "", "", content); err != nil {
			t.Fatal(err)
		}
	}
	// Stray files never show up: temp files, other extensions, invalid names.
	for _, name := range []string{".tmp-x", "notes.txt", "Upper.md", "a..md"} {
		if err := os.WriteFile(filepath.Join(dir, project, name), []byte("# stray"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(project, "")
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	// RFC 3339 strings trim trailing zeros, so ordering must use the times themselves.
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for slug, at := range map[string]time.Time{"alpha": base, "beta": base.Add(500 * time.Millisecond), "gamma": base.Add(-time.Second)} {
		if err := os.Chtimes(filepath.Join(dir, project, slug+".md"), at, at); err != nil {
			t.Fatal(err)
		}
	}
	list, err = s.List(project, "")
	if err != nil || len(list) != 3 || list[0].Slug != "beta" || list[1].Slug != "alpha" || list[2].Slug != "gamma" {
		t.Fatalf("list is not newest first: %+v, %v", list, err)
	}
	found, err := s.List(project, "red")
	if err != nil || len(found) != 2 {
		t.Fatalf("search = %+v, %v", found, err)
	}
	if got := preview("# T\n- [ ] one\n2. two\n> three\nfour"); got != "one two three four" {
		t.Fatalf("preview = %q", got)
	}
	if found[0].Preview == "" || found[0].Content != nil {
		t.Fatalf("list entries carry a preview, not content: %+v", found[0])
	}
}

func TestSymlinksAndProjectPathsAreRejected(t *testing.T) {
	s, dir := newStore(t)
	const project = "proj_c"
	if _, err := s.Create(project, "real", "", "# Real"); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("# Secret"), 0600); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(dir, project)
	if err := os.Symlink(outside, filepath.Join(projectDir, "escape.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.md", filepath.Join(projectDir, "alias.md")); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"escape", "alias"} {
		if _, err := s.Get(project, slug); !IsNotRegular(err) {
			t.Errorf("Get(%s) through a symlink: %v", slug, err)
		}
		if _, err := s.Update(project, slug, "x", "", true); !IsNotRegular(err) {
			t.Errorf("Update(%s) through a symlink: %v", slug, err)
		}
		if err := s.Delete(project, slug, ""); !IsNotRegular(err) {
			t.Errorf("Delete(%s) through a symlink: %v", slug, err)
		}
	}
	if data, _ := os.ReadFile(outside); string(data) != "# Secret" {
		t.Fatal("a write followed the symlink")
	}
	list, err := s.List(project, "")
	if err != nil || len(list) != 1 || list[0].Slug != "real" {
		t.Fatalf("list included a symlink: %+v, %v", list, err)
	}

	// A symlinked project directory is refused, not followed.
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, "proj_link")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("proj_link", "", "", "# x"); err == nil {
		t.Fatal("created a note through a symlinked project directory")
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatal("wrote through a symlinked project directory")
	}
	for _, project := range []string{"", ".", "..", "../x", "a/b", ".hidden"} {
		if _, err := s.Create(project, "", "", "# x"); !errors.Is(err, ErrInvalidProject) {
			t.Errorf("Create in project %q: %v", project, err)
		}
	}
}

func TestSizeAndContentLimits(t *testing.T) {
	s, dir := newStore(t)
	const project = "proj_d"
	if _, err := s.Create(project, "", "", strings.Repeat("a", MaxBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized create: %v", err)
	}
	if _, err := s.Create(project, "", "", "a\x00b"); !errors.Is(err, ErrInvalidContent) {
		t.Fatalf("NUL create: %v", err)
	}
	if _, err := s.Create(project, "", "", string([]byte{0xff, 0xfe})); !errors.Is(err, ErrInvalidContent) {
		t.Fatalf("invalid UTF-8 create: %v", err)
	}
	big, err := s.Create(project, "big", "", strings.Repeat("b", MaxBytes))
	if err != nil {
		t.Fatal(err)
	}
	// A file grown past the cap by another program is listed but not opened.
	if err := os.WriteFile(filepath.Join(dir, project, "big.md"), []byte(strings.Repeat("c", MaxBytes+10)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(project, "big"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized read: %v", err)
	}
	if _, err := s.Update(project, "big", "small", big.Version, true); err != nil {
		t.Fatalf("force shrink: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, project)); len(entries) != 1 {
		t.Fatalf("temporary files were left behind: %v", entries)
	}
}

func TestUnavailableStore(t *testing.T) {
	if _, err := New("").List("proj", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("empty dir: %v", err)
	}
}

func TestForcedSaveRespectsCapAndListKeepsNewest(t *testing.T) {
	s, dir := newStore(t)
	const project = "proj_cap"
	if _, err := s.Create(project, "first", "", "# first"); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(dir, project)
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 1; i < MaxNotes; i++ {
		path := filepath.Join(projectDir, fmt.Sprintf("n%04d.md", i))
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Update(project, "overflow", "x", "", true); !errors.Is(err, ErrTooMany) {
		t.Fatalf("forced save past the cap: %v", err)
	}
	if _, err := s.Create(project, "", "", "# x"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("create past the cap: %v", err)
	}
	// A file copied in by hand pushes the folder past the cap; the newest note still lists.
	newest := filepath.Join(projectDir, "zz-newest.md")
	if err := os.WriteFile(newest, []byte("# Newest"), 0600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(newest, future, future); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(project, "")
	if err != nil || len(list) != MaxNotes || list[0].Slug != "zz-newest" {
		t.Fatalf("list = %d notes, first %+v, %v", len(list), list[0], err)
	}
}

func TestReadsDuringAtomicSavesNeverFail(t *testing.T) {
	s, _ := newStore(t)
	const project = "proj_race"
	note, err := s.Create(project, "busy", "", "# Busy\n0")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	writerDone := make(chan error, 1)
	go func() {
		version := note.Version
		for i := 1; i <= 300; i++ {
			saved, err := s.Update(project, "busy", fmt.Sprintf("# Busy\n%d", i), version, false)
			if err != nil {
				writerDone <- err
				return
			}
			version = saved.Version
		}
		writerDone <- nil
	}()
	readErrs := make(chan error, 4)
	for range 4 {
		go func() {
			for {
				select {
				case <-stop:
					readErrs <- nil
					return
				default:
				}
				if got, err := s.Get(project, "busy"); err != nil || !strings.HasPrefix(*got.Content, "# Busy\n") {
					readErrs <- fmt.Errorf("Get during save: %v", err)
					return
				}
				if list, err := s.List(project, ""); err != nil || len(list) != 1 {
					readErrs <- fmt.Errorf("List during save: %d notes, %v", len(list), err)
					return
				}
			}
		}()
	}
	if err := <-writerDone; err != nil {
		t.Fatal(err)
	}
	close(stop)
	for range 4 {
		if err := <-readErrs; err != nil {
			t.Fatal(err)
		}
	}
}
