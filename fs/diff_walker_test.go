/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/containerd/continuity/fs/fstest"
)

// TestDiffHardlinks checks that a tree containing cross-directory hard links
// diffs cleanly (no spurious modifications), keeps every link path in the
// output and is deterministic across repeated runs.
func TestDiffHardlinks(t *testing.T) {
	skipDiffTestOnWindows(t)
	base := fstest.Apply(
		fstest.CreateDir("/d1", 0o755),
		fstest.CreateDir("/d2", 0o755),
		fstest.CreateFile("/d1/original", []byte("content"), 0o644),
		fstest.Link("/d1/original", "/d2/link"),
	)
	diff := fstest.Apply(
		fstest.Link("/d1/original", "/d2/another"),
	)

	t1 := t.TempDir()
	t2 := t.TempDir()
	if err := base.Apply(t1); err != nil {
		t.Fatalf("apply base: %v", err)
	}
	if err := CopyDir(t2, t1); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if err := diff.Apply(t2); err != nil {
		t.Fatalf("apply diff: %v", err)
	}

	var collected []collectedChange
	if err := Changes(context.Background(), t1, t2, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
		collected = append(collected, collectedChange{kind: k, path: p, err: err})
		return nil
	}); err != nil {
		t.Fatalf("hardlink changes: %v", err)
	}

	// The only real change is the added link; existing hard-linked paths stay
	// unmodified, and every link path remains represented.
	var adds []string
	for _, c := range collected {
		if c.err != nil {
			t.Fatalf("unexpected diagnostic: %+v", c)
		}
		switch c.kind {
		case ChangeKindAdd:
			adds = append(adds, c.path)
		case ChangeKindModify, ChangeKindDelete:
			t.Fatalf("unexpected %v for %q", c.kind, c.path)
		}
	}
	if len(adds) != 1 || adds[0] != "/d2/another" {
		t.Fatalf("expected only add of /d2/another, got %+v", collected)
	}

	// Repeated diffs over the same tree must produce the same ordered output.
	var again []collectedChange
	if err := Changes(context.Background(), t1, t2, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
		again = append(again, collectedChange{kind: k, path: p, err: err})
		return nil
	}); err != nil {
		t.Fatalf("second hardlink changes: %v", err)
	}
	if len(again) != len(collected) {
		t.Fatalf("non-deterministic hardlink diff: %+v vs %+v", collected, again)
	}
	for i := range again {
		if again[i] != collected[i] {
			t.Fatalf("non-deterministic hardlink order:\n%+v\nvs\n%+v", collected, again)
		}
	}
}

// TestDiffSymlinkLoop checks symlink loops and broken links are reported as
// ordinary path entries and never followed, so identical trees diff to empty.
func TestDiffSymlinkLoop(t *testing.T) {
	skipDiffTestOnWindows(t)
	tree := fstest.Apply(
		fstest.CreateDir("/dir", 0o755),
		fstest.CreateFile("/dir/real", []byte("real"), 0o644),
		fstest.Symlink("/loop", "/loop"),
		fstest.Symlink("/dir", "/dirlink"),
		fstest.Symlink("/missing/target", "/broken"),
	)

	t1 := t.TempDir()
	t2 := t.TempDir()
	if err := tree.Apply(t1); err != nil {
		t.Fatalf("apply base: %v", err)
	}
	if err := CopyDir(t2, t1); err != nil {
		t.Fatalf("copy: %v", err)
	}

	changes, err := collectChanges(t1, t2)
	if err != nil {
		t.Fatalf("changes with symlink loops: %v", err)
	}
	if len(changes) != 0 {
		t.Fatalf("identical trees with symlink loops must not differ, got: %+v", changes)
	}
}

// TestDiffSymlinkTargetChange verifies a changed symlink target is detected as
// a modify even though the link itself is never followed. With whole-second
// timestamps (as produced by tar archives), sameFile compares the targets.
func TestDiffSymlinkTargetChange(t *testing.T) {
	skipDiffTestOnWindows(t)
	tt := time.Now().Truncate(time.Second)
	base := fstest.Apply(
		fstest.Symlink("/a", "/link"),
		fstest.Lchtimes("/link", tt, tt),
	)
	diff := fstest.Apply(
		fstest.Remove("/link"),
		fstest.Symlink("/b", "/link"),
		fstest.Lchtimes("/link", tt, tt),
	)

	t1 := t.TempDir()
	t2 := t.TempDir()
	if err := base.Apply(t1); err != nil {
		t.Fatalf("apply base: %v", err)
	}
	if err := CopyDir(t2, t1); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if err := diff.Apply(t2); err != nil {
		t.Fatalf("apply diff: %v", err)
	}

	var collected []collectedChange
	if err := Changes(context.Background(), t1, t2, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
		collected = append(collected, collectedChange{kind: k, path: p, err: err})
		return nil
	}); err != nil {
		t.Fatalf("symlink changes: %v", err)
	}
	if len(collected) != 1 {
		t.Fatalf("expected a single change, got %+v", collected)
	}
	if collected[0].kind != ChangeKindModify || collected[0].path != "/link" {
		t.Fatalf("expected modify of /link, got %+v", collected[0])
	}

	// And an unchanged target under the same conditions must produce nothing.
	t3 := t.TempDir()
	t4 := t.TempDir()
	same := fstest.Apply(
		fstest.Symlink("/a", "/link"),
		fstest.Lchtimes("/link", tt, tt),
	)
	if err := same.Apply(t3); err != nil {
		t.Fatalf("apply t3: %v", err)
	}
	if err := CopyDir(t4, t3); err != nil {
		t.Fatalf("copy: %v", err)
	}
	var none []collectedChange
	if err := Changes(context.Background(), t3, t4, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
		none = append(none, collectedChange{kind: k, path: p, err: err})
		return nil
	}); err != nil {
		t.Fatalf("unchanged symlink changes: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("expected no changes for identical symlink, got %+v", none)
	}
}

// collectedChange records everything the ChangeFunc receives, including
// diagnostics.
type collectedChange struct {
	kind ChangeKind
	path string
	err  error
}

// TestDiffUnreadableDirectory verifies an unreadable directory surfaces a
// locatable diagnostic through the ChangeFunc while other paths are still
// diffed and the overall call succeeds.
func TestDiffUnreadableDirectory(t *testing.T) {
	skipDiffTestOnWindows(t)
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	t1 := t.TempDir()
	t2 := t.TempDir()

	build := fstest.Apply(
		fstest.CreateDir("/noread", 0o000),
		fstest.CreateDir("/ok", 0o755),
		fstest.CreateFile("/ok/file", []byte("same"), 0o644),
	)
	if err := build.Apply(t1); err != nil {
		t.Fatalf("apply base: %v", err)
	}
	if err := build.Apply(t2); err != nil {
		t.Fatalf("apply upper: %v", err)
	}
	if err := fstest.CreateFile("/added", []byte("new"), 0o644).Apply(t2); err != nil {
		t.Fatalf("apply upper-only change: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(t1, "noread"), 0o755)
		_ = os.Chmod(filepath.Join(t2, "noread"), 0o755)
	})

	var collected []collectedChange
	err := Changes(context.Background(), t1, t2, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
		collected = append(collected, collectedChange{kind: k, path: p, err: err})
		return nil
	})
	if err != nil {
		t.Fatalf("Changes must not fail on an unreadable directory: %v", err)
	}

	var (
		sawPermission bool
		sawAdd        bool
	)
	for _, c := range collected {
		if c.err != nil {
			if c.path != "/noread" || !errors.Is(c.err, os.ErrPermission) {
				t.Fatalf("unexpected diagnostic %+v", c)
			}
			sawPermission = true
		}
		if c.kind == ChangeKindAdd && c.path == "/added" {
			sawAdd = true
		}
	}
	if !sawPermission {
		t.Fatalf("expected a permission diagnostic for /noread, got %+v", collected)
	}
	if !sawAdd {
		t.Fatalf("expected /added to still be diffed, got %+v", collected)
	}
}

// TestDiffUnreadableOnlyOneSide verifies a diagnostic on just one tree, at a
// path interleaved lexically with normal entries on the other tree, is
// reported on its own entry without swallowing or duplicating the other side's
// changes.
func TestDiffUnreadableOnlyOneSide(t *testing.T) {
	skipDiffTestOnWindows(t)
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	t1 := t.TempDir()
	t2 := t.TempDir()

	if err := fstest.Apply(
		fstest.CreateDir("/noread", 0o000),
		fstest.CreateFile("/zzz", []byte("base"), 0o644),
	).Apply(t1); err != nil {
		t.Fatalf("apply base: %v", err)
	}
	if err := fstest.Apply(
		// Readable on the upper side, with a child that would otherwise be
		// diffed, interleaved around the unreadable base entry.
		fstest.CreateDir("/noread", 0o755),
		fstest.CreateFile("/noread/child", []byte("c"), 0o644),
		fstest.CreateFile("/aaa", []byte("new"), 0o644),
	).Apply(t2); err != nil {
		t.Fatalf("apply upper: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(t1, "noread"), 0o755) })

	var (
		diags  []collectedChange
		others []collectedChange
	)
	err := Changes(context.Background(), t1, t2, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
		c := collectedChange{kind: k, path: p, err: err}
		if err != nil {
			diags = append(diags, c)
		} else {
			others = append(others, c)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Changes must succeed despite one-side diagnostic: %v", err)
	}

	if len(diags) != 1 || diags[0].path != "/noread" || !errors.Is(diags[0].err, os.ErrPermission) {
		t.Fatalf("expected one /noread permission diagnostic, got %+v", diags)
	}

	// The upper-side additions must still be reported.
	adds := map[string]bool{}
	for _, c := range others {
		if c.kind == ChangeKindAdd {
			adds[c.path] = true
		}
	}
	for _, want := range []string{"/aaa", "/noread/child"} {
		if !adds[want] {
			t.Fatalf("expected add of %q alongside diagnostic, got %+v", want, others)
		}
	}
}

// TestDiffDeterministicAcrossRuns asserts repeated diffs of the same complex
// tree (hard links + symlink loop) return changes in the same path order.
func TestDiffDeterministicAcrossRuns(t *testing.T) {
	skipDiffTestOnWindows(t)
	tree := fstest.Apply(
		fstest.CreateDir("/a", 0o755),
		fstest.CreateDir("/b", 0o755),
		fstest.CreateFile("/a/f", []byte("x"), 0o644),
		fstest.Link("/a/f", "/b/h"),
		fstest.Symlink("/loop", "/loop"),
	)
	t1 := t.TempDir()
	t2 := t.TempDir()
	if err := tree.Apply(t1); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := CopyDir(t2, t1); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if err := fstest.CreateFile("/a/new", []byte("n"), 0o644).Apply(t2); err != nil {
		t.Fatalf("apply change: %v", err)
	}

	run := func() []collectedChange {
		var out []collectedChange
		if err := Changes(context.Background(), t1, t2, func(k ChangeKind, p string, _ os.FileInfo, err error) error {
			out = append(out, collectedChange{kind: k, path: p, err: err})
			return nil
		}); err != nil {
			t.Fatalf("changes: %v", err)
		}
		return out
	}

	first := run()
	second := run()
	if len(first) != len(second) {
		t.Fatalf("non-deterministic change count: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("non-deterministic order at %d:\n%+v\nvs\n%+v", i, first, second)
		}
	}
}
