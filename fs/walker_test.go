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
	"runtime"
	"testing"

	"github.com/containerd/continuity/fs/fstest"
)

// collectWalkerPaths runs pathWalk and returns the emitted entries in order.
func collectWalkerPaths(t *testing.T, root string) []*currentPath {
	t.Helper()
	ch := make(chan *currentPath)
	walkErr := make(chan error, 1)
	go func() {
		defer close(ch)
		walkErr <- pathWalk(context.Background(), root, ch)
	}()

	var got []*currentPath
	for cp := range ch {
		got = append(got, cp)
	}
	if err := <-walkErr; err != nil {
		t.Fatalf("pathWalk failed: %v", err)
	}
	return got
}

func pathsOf(entries []*currentPath) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.path)
	}
	return out
}

// TestPathWalkDeterministicOrder checks the walker emits entries in sorted
// lexical order independent of directory read order, and that re-running the
// walk over the same tree yields an identical sequence.
func TestPathWalkDeterministicOrder(t *testing.T) {
	skipDiffTestOnWindows(t)
	root := t.TempDir()
	applier := fstest.Apply(
		fstest.CreateDir("/zdir", 0o755),
		fstest.CreateFile("/zdir/b", []byte("b"), 0o644),
		fstest.CreateFile("/zdir/a", []byte("a"), 0o644),
		fstest.CreateDir("/mdir", 0o755),
		fstest.CreateFile("/mdir/file", []byte("f"), 0o644),
		fstest.CreateFile("/afile", []byte("a"), 0o644),
	)
	if err := applier.Apply(root); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	want := []string{
		"/afile",
		"/mdir",
		"/mdir/file",
		"/zdir",
		"/zdir/a",
		"/zdir/b",
	}

	first := pathsOf(collectWalkerPaths(t, root))
	second := pathsOf(collectWalkerPaths(t, root))

	if len(first) != len(want) {
		t.Fatalf("expected %d entries %v, got %v", len(want), want, first)
	}
	for i := range want {
		if first[i] != want[i] {
			t.Fatalf("entry %d: expected %q, got %q (full: %v)", i, want[i], first[i], first)
		}
		if second[i] != want[i] {
			t.Fatalf("second walk entry %d: expected %q, got %q (full: %v)", i, want[i], second[i], second)
		}
	}
}

// TestPathWalkHardlinkReference verifies cross-directory hard links share one
// inode identity: the first path is the source and later paths carry a stable
// reference to it. Every path is still emitted so the diff shape is unchanged.
func TestPathWalkHardlinkReference(t *testing.T) {
	skipDiffTestOnWindows(t)
	root := t.TempDir()
	applier := fstest.Apply(
		fstest.CreateDir("/d1", 0o755),
		fstest.CreateDir("/d2", 0o755),
		fstest.CreateFile("/d1/original", []byte("hardlinked content"), 0o644),
		fstest.Link("/d1/original", "/d2/link"),
		fstest.Link("/d1/original", "/d2/another"),
	)
	if err := applier.Apply(root); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	byPath := map[string]*currentPath{}
	for _, cp := range collectWalkerPaths(t, root) {
		byPath[cp.path] = cp
	}

	orig, ok := byPath["/d1/original"]
	if !ok {
		t.Fatalf("missing /d1/original in %v", pathsOf(collectWalkerPaths(t, root)))
	}
	if orig.linkSource != "" {
		t.Fatalf("first inode occurrence must not be a link, got source %q", orig.linkSource)
	}

	for _, p := range []string{"/d2/link", "/d2/another"} {
		cp, ok := byPath[p]
		if !ok {
			t.Fatalf("missing %s; all hardlink paths must still be emitted", p)
		}
		if cp.linkSource != "/d1/original" {
			t.Fatalf("%s: expected stable link source %q, got %q", p, "/d1/original", cp.linkSource)
		}
	}
}

// TestPathWalkSymlinkLoopsAndBroken checks that symlinks are never followed:
// a self-referential loop cannot make the walk recurse, a link to a directory
// is not traversed into, a broken link is still reported, and nothing escapes
// the root through an absolute target.
func TestPathWalkSymlinkLoopsAndBroken(t *testing.T) {
	skipDiffTestOnWindows(t)
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0o644); err != nil {
		t.Fatalf("setup outside file: %v", err)
	}
	applier := fstest.Apply(
		fstest.CreateDir("/dir", 0o755),
		fstest.CreateFile("/dir/real", []byte("real"), 0o644),
		// Symlink loop: points at itself.
		fstest.Symlink("/loop", "/loop"),
		// Symlink to a directory inside the root; must not be descended into.
		fstest.Symlink("/dir", "/dirlink"),
		// Broken link: target does not exist.
		fstest.Symlink("/does/not/exist", "/broken"),
		// Absolute target outside the root; must not be followed out.
		fstest.Symlink(outside, "/outside-link"),
	)
	if err := applier.Apply(root); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	entries := collectWalkerPaths(t, root)
	got := pathsOf(entries)

	want := []string{
		"/broken",
		"/dir",
		"/dir/real",
		"/dirlink",
		"/loop",
		"/outside-link",
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d entries %v, got %v", len(want), want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d: expected %q, got %q (full: %v)", i, want[i], got[i], got)
		}
	}

	// The outside file must never appear, even as a child of the link.
	for _, p := range got {
		if p == "/outside-link/secret" || p == "/dirlink/real" {
			t.Fatalf("walker followed a symlink: %q", p)
		}
	}

	for _, cp := range entries {
		if cp.err != nil {
			t.Fatalf("unexpected diagnostic for %q: %v", cp.path, cp.err)
		}
		if cp.f != nil && cp.f.Mode()&os.ModeSymlink != 0 && cp.linkSource != "" {
			t.Fatalf("symlink %q must not be tracked as a hard link", cp.path)
		}
	}
}

// TestPathWalkUnreadableDirectory verifies an unreadable directory produces a
// locatable diagnostic while sibling paths continue to be processed.
func TestPathWalkUnreadableDirectory(t *testing.T) {
	skipDiffTestOnWindows(t)
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	root := t.TempDir()
	applier := fstest.Apply(
		fstest.CreateDir("/noread", 0o000),
		fstest.CreateDir("/readable", 0o755),
		fstest.CreateFile("/readable/file", []byte("ok"), 0o644),
		fstest.CreateFile("/top", []byte("top"), 0o644),
	)
	if err := applier.Apply(root); err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	// Restore permissions so TempDir cleanup can remove the tree.
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "noread"), 0o755) })

	entries := collectWalkerPaths(t, root)

	var (
		sawDiagnostic bool
		gotPaths      []string
	)
	for _, cp := range entries {
		gotPaths = append(gotPaths, cp.path)
		if cp.err != nil {
			if cp.path != "/noread" {
				t.Fatalf("unexpected diagnostic for %q: %v", cp.path, cp.err)
			}
			if !errors.Is(cp.err, os.ErrPermission) {
				t.Fatalf("expected permission error for /noread, got: %v", cp.err)
			}
			sawDiagnostic = true
			continue
		}
	}
	if !sawDiagnostic {
		t.Fatalf("walker never reported the unreadable directory: %v", gotPaths)
	}

	// Siblings and the readable subtree must still have been processed.
	for _, want := range []string{"/readable", "/readable/file", "/top"} {
		found := false
		for _, p := range gotPaths {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected %q to still be walked, got %v", want, gotPaths)
		}
	}
}

// TestPathWalkRootError ensures a missing root is a fatal, wrapped error
// rather than a silently empty walk.
func TestPathWalkRootError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix-style permission semantics")
	}
	ch := make(chan *currentPath, 1)
	err := pathWalk(context.Background(), filepath.Join(t.TempDir(), "missing"), ch)
	if err == nil {
		t.Fatal("expected an error for a missing walk root")
	}
	if len(ch) != 0 {
		t.Fatalf("no entries expected for a missing root, got %d", len(ch))
	}
}
