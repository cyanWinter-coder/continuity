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
	"strings"
	"testing"

	"github.com/containerd/continuity/fs/fstest"
)

// buildSource creates a tree mixing directories, regular files, a hard link
// and a symlink.
func buildSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	apply := fstest.Apply(
		fstest.CreateDir("/etc", 0o755),
		fstest.CreateFile("/etc/hosts", []byte("localhost 127.0.0.1"), 0o644),
		fstest.Link("/etc/hosts", "/etc/hosts.allow"),
		fstest.CreateDir("/usr/local/lib", 0o755),
		fstest.CreateFile("/usr/local/lib/libnothing.so", []byte{0x00, 0x00}, 0o755),
		fstest.Symlink("libnothing.so", "/usr/local/lib/libnothing.so.2"),
		fstest.CreateFile("/top.txt", []byte("top-level"), 0o640),
	)
	if err := apply.Apply(src); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return src
}

// TestCopyDirRollbackFreshTarget verifies that a failure midway through a
// copy into a non-existent destination removes every entry this call
// created.
func TestCopyDirRollbackFreshTarget(t *testing.T) {
	src := buildSource(t)
	dst := filepath.Join(t.TempDir(), "dst")

	c := &copier{
		ctx:    context.Background(),
		opts:   &copyDirOpts{},
		inodes: map[uint64]string{},
		failAt: func(target string) error {
			if filepath.Base(target) == "libnothing.so" {
				return errors.New("injected failure")
			}
			return nil
		},
	}
	err := c.copyTree(dst, src, true)
	if err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("expected injected failure, got: %v", err)
	}

	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("created destination should have been rolled back, stat err: %v", err)
	}
}

// TestCopyDirRollbackPreservesPreexisting verifies that data present before
// the copy is byte-for-byte restored, while created entries disappear.
func TestCopyDirRollbackPreservesPreexisting(t *testing.T) {
	src := buildSource(t)
	dst := t.TempDir()

	// Pre-existing data: an overwritten file and an unrelated file.
	oldHosts := []byte("old hosts content")
	extra := []byte("do not touch me")
	if err := os.MkdirAll(filepath.Join(dst, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "etc/hosts"), oldHosts, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "extra.txt"), extra, 0o644); err != nil {
		t.Fatal(err)
	}

	c := &copier{
		ctx:    context.Background(),
		opts:   &copyDirOpts{},
		inodes: map[uint64]string{},
		failAt: func(target string) error {
			if filepath.Base(target) == "libnothing.so.2" {
				return errors.New("injected failure")
			}
			return nil
		},
	}
	err := c.copyTree(dst, src, true)
	if err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("expected injected failure, got: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dst, "etc/hosts"))
	if err != nil {
		t.Fatalf("pre-existing hosts missing after rollback: %v", err)
	}
	if string(got) != string(oldHosts) {
		t.Fatalf("pre-existing content altered: got %q want %q", got, oldHosts)
	}
	got, err = os.ReadFile(filepath.Join(dst, "extra.txt"))
	if err != nil {
		t.Fatalf("unrelated file missing after rollback: %v", err)
	}
	if string(got) != string(extra) {
		t.Fatalf("unrelated file altered: got %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dst, "top.txt")); !os.IsNotExist(err) {
		t.Fatalf("created file should have been rolled back")
	}
	if _, err := os.Lstat(filepath.Join(dst, "usr")); !os.IsNotExist(err) {
		t.Fatalf("created directory tree should have been rolled back")
	}
	if leftovers := findReserved(t, dst); len(leftovers) != 0 {
		t.Fatalf("reserved entries left behind: %v", leftovers)
	}
}

// TestCopyDirCancellation exercises the public context API.
func TestCopyDirCancellation(t *testing.T) {
	src := buildSource(t)
	dst := filepath.Join(t.TempDir(), "dst")

	ctx, cancel := context.WithCancel(context.Background())
	c := &copier{
		ctx:    ctx,
		opts:   &copyDirOpts{},
		inodes: map[uint64]string{},
		failAt: func(target string) error {
			cancel()
			return nil
		},
	}
	err := c.copyTree(dst, src, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %v", err)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("destination should be fully rolled back after cancellation")
	}
}

// TestCopyDirIdempotent reruns the same copy and requires an equal tree each
// time with no reserved entries lingering.
func TestCopyDirIdempotent(t *testing.T) {
	src := buildSource(t)
	dst := filepath.Join(t.TempDir(), "dst")

	for i := range 3 {
		if err := CopyDir(dst, src); err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		if err := fstest.CheckDirectoryEqual(src, dst); err != nil {
			t.Fatalf("iteration %d mismatch: %v", i, err)
		}
		if leftovers := findReserved(t, dst); len(leftovers) != 0 {
			t.Fatalf("iteration %d reserved entries: %v", i, leftovers)
		}
	}
}

// TestSweepRestoresInterruptedPublish models a crash after an existing entry
// was moved to a backup but before the new entry was published: sweep must
// hand the old entry back.
func TestSweepRestoresInterruptedPublish(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "f")
	old := []byte("old")
	if err := os.WriteFile(final, old, 0o644); err != nil {
		t.Fatal(err)
	}
	backup, err := mktempName(final, copyBakSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(final, backup); err != nil {
		t.Fatal(err)
	}

	if err := sweepDir(dir); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	got, err := os.ReadFile(final)
	if err != nil {
		t.Fatalf("final entry not restored: %v", err)
	}
	if string(got) != string(old) {
		t.Fatalf("restored content mismatch: got %q want %q", got, old)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup should be gone after restore")
	}
}

// TestSweepDiscardsStaleTempAndBackup models a crash after a successful
// rename: the stale temp is removed and the leftover backup is discarded
// because the new entry is already in place.
func TestSweepDiscardsStaleTempAndBackup(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "f")
	next := []byte("new")
	if err := os.WriteFile(final, next, 0o644); err != nil {
		t.Fatal(err)
	}
	backup, err := mktempName(final, copyBakSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp, err := mktempName(final, copyTmpSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("half-written"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := sweepDir(dir); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	got, err := os.ReadFile(final)
	if err != nil {
		t.Fatalf("published entry disappeared: %v", err)
	}
	if string(got) != string(next) {
		t.Fatalf("published entry altered: got %q want %q", got, next)
	}
	for _, p := range []string{backup, tmp} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("reserved entry survives sweep: %s", p)
		}
	}
}

// TestCopyDirRecoversAfterSimulatedCrash leaves reserved entries on disk,
// then reruns CopyDir and expects full convergence.
func TestCopyDirRecoversAfterSimulatedCrash(t *testing.T) {
	src := buildSource(t)
	dst := t.TempDir()

	// Pretend a previous run crashed mid-publish of top.txt.
	final := filepath.Join(dst, "top.txt")
	backup, err := mktempName(final, copyBakSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("previous version"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp, err := mktempName(final, copyTmpSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := CopyDir(dst, src); err != nil {
		t.Fatalf("rerun after crash: %v", err)
	}
	if err := fstest.CheckDirectoryEqual(src, dst); err != nil {
		t.Fatalf("tree mismatch after recovery: %v", err)
	}
	if leftovers := findReserved(t, dst); len(leftovers) != 0 {
		t.Fatalf("reserved entries survive: %v", leftovers)
	}
}

// TestHardlinkAndRegularContentEqual ensures hard links and ordinary copies
// resolve to identical bytes.
func TestHardlinkAndRegularContentEqual(t *testing.T) {
	src := buildSource(t)
	dst := filepath.Join(t.TempDir(), "dst")
	if err := CopyDir(dst, src); err != nil {
		t.Fatal(err)
	}

	a := filepath.Join(dst, "etc/hosts")
	b := filepath.Join(dst, "etc/hosts.allow")
	ca, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(ca) != string(cb) {
		t.Fatalf("hard link contents diverged: %q vs %q", ca, cb)
	}
	assertHardlinkIdentity(t, a, b)
}

// TestReservedPathRejected makes sure callers cannot place data under a name
// the protocol treats as working state.
func TestReservedPathRejected(t *testing.T) {
	if err := checkReserved(filepath.Join(t.TempDir(), "x"+copyTmpSuffix+"abc")); err == nil {
		t.Fatal("reserved tmp path accepted")
	}
	if err := checkReserved(filepath.Join(t.TempDir(), "x"+copyBakSuffix+"abc")); err == nil {
		t.Fatal("reserved backup path accepted")
	}
	if err := checkReserved(filepath.Join(t.TempDir(), "normal")); err != nil {
		t.Fatalf("ordinary path rejected: %v", err)
	}
}

// TestCopyDirDurableSync exercises the WithCopyDirSync option end to end.
func TestCopyDirDurableSync(t *testing.T) {
	src := buildSource(t)
	dst := filepath.Join(t.TempDir(), "dst")
	if err := CopyDir(dst, src, WithCopyDirSync()); err != nil {
		t.Fatalf("durable copy: %v", err)
	}
	if err := fstest.CheckDirectoryEqual(src, dst); err != nil {
		t.Fatalf("durable copy mismatch: %v", err)
	}
}

func findReserved(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if strings.Contains(name, copyTmpSuffix) || strings.Contains(name, copyBakSuffix) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return found
}

func TestMktempNameUnique(t *testing.T) {
	target := filepath.Join(t.TempDir(), "f")
	seen := map[string]struct{}{}
	for range 16 {
		name, err := mktempName(target, copyTmpSuffix)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := seen[name]; ok {
			t.Fatalf("duplicate temp name: %s", name)
		}
		seen[name] = struct{}{}
	}
	if len(seen) != 16 {
		t.Fatalf("want 16 unique names, got %d", len(seen))
	}
}

func TestSweepEmptyDir(t *testing.T) {
	if err := sweepDir(t.TempDir()); err != nil {
		t.Fatalf("sweep on empty dir: %v", err)
	}
}

// TestSweepDoubleSuffix covers a backup whose original name itself contains
// the temporary marker; the final path must be reconstructed verbatim.
func TestSweepDoubleSuffix(t *testing.T) {
	dir := t.TempDir()
	origName := "a" + copyTmpSuffix + "deadbeef"
	final := filepath.Join(dir, origName)
	backup := final + copyBakSuffix + "cafe1234"
	if err := os.WriteFile(backup, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sweepDir(dir); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, err := os.Lstat(final); err != nil {
		t.Fatalf("final entry %s not restored: %v", origName, err)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup should be gone")
	}
}

// TestCopyDirSourceWithReservedName ensures source files whose names contain
// the marker substrands are rejected explicitly rather than being mistaken
// for copy working state and silently deleted by a later sweep.
func TestCopyDirSourceWithReservedName(t *testing.T) {
	src := t.TempDir()
	name := "data" + copyTmpSuffix + "user-supplied"
	if err := os.WriteFile(filepath.Join(src, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "dst")
	if err := CopyDir(dst, src); err == nil {
		t.Fatal("expected reserved-name rejection, copy succeeded")
	}
	// The source itself must never be touched.
	if _, err := os.Lstat(filepath.Join(src, name)); err != nil {
		t.Fatalf("source with reserved name altered: %v", err)
	}
}

// TestRollbackPreservesPreexistingDirMode ensures metadata of a directory the
// caller already owned is not mutated when the copy fails later.
func TestRollbackPreservesPreexistingDirMode(t *testing.T) {
	src := buildSource(t)
	dst := t.TempDir()

	sub := filepath.Join(dst, "etc")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	const wantMode os.FileMode = 0o711
	if err := os.Chmod(sub, wantMode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })

	c := &copier{
		ctx:    context.Background(),
		opts:   &copyDirOpts{},
		inodes: map[uint64]string{},
		failAt: func(target string) error {
			if filepath.Base(target) == "top.txt" {
				return errors.New("injected failure")
			}
			return nil
		},
	}
	if err := c.copyTree(dst, src, true); err == nil {
		t.Fatal("expected injected failure")
	}

	st, err := os.Lstat(sub)
	if err != nil {
		t.Fatalf("pre-existing directory missing: %v", err)
	}
	if got := st.Mode().Perm(); got != wantMode {
		t.Fatalf("pre-existing directory mode mutated: got %o want %o", got, wantMode)
	}
}
