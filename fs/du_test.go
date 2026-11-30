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
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/containerd/continuity/fs/fstest"
)

var errNotImplemented = errors.New("check not implemented")

func TestUsage(t *testing.T) {
	align, dirs, err := getTmpAlign(t)
	if err != nil {
		t.Fatal(err)
	}

	type testCase struct {
		name string
		fs   fstest.Applier
		size int64
	}
	testCases := []testCase{
		{
			name: "SingleSmallFile",
			fs: fstest.Apply(
				fstest.CreateDir("/dir", 0o755),
				fstest.CreateRandomFile("/dir/file", 1, 5, 0o644),
			),
			size: dirs(2) + align(5),
		},
		{
			name: "MultipleSmallFile",
			fs: fstest.Apply(
				fstest.CreateDir("/dir", 0o755),
				fstest.CreateRandomFile("/dir/file1", 2, 5, 0o644),
				fstest.CreateRandomFile("/dir/file2", 3, 5, 0o644),
			),
			size: dirs(2) + align(5)*2,
		},
		{
			name: "BiggerFiles",
			fs: fstest.Apply(
				fstest.CreateDir("/dir", 0o755),
				fstest.CreateRandomFile("/dir/file1", 4, 5, 0o644),
				fstest.CreateRandomFile("/dir/file2", 5, 1024, 0o644),
				fstest.CreateRandomFile("/dir/file3", 6, 50*1024, 0o644),
			),
			size: dirs(2) + align(5) + align(1024) + align(50*1024),
		},
	}
	if runtime.GOOS != "windows" {
		testCases = append(testCases, []testCase{
			{
				name: "Hardlinks",
				fs: fstest.Apply(
					fstest.CreateDir("/dir", 0o755),
					fstest.CreateRandomFile("/dir/file1", 11, 60*1024, 0o644),
					fstest.Link("/dir/file1", "/dir/link1"),
				),
				size: dirs(2) + align(60*1024),
			},
		}...)
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		testCases = append(testCases, []testCase{
			{
				name: "HardlinkSparsefile",
				fs: fstest.Apply(
					fstest.CreateDir("/dir", 0o755),
					createSparseFile("/dir/file1", 10, 0o644, 30*1024, 1024*1024*1024, 30*1024),
					fstest.Link("/dir/file1", "/dir/link1"),
				),
				size: dirs(2) + align(30*1024)*2,
			},
		}...)
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		testCases = append(testCases, []testCase{
			{
				name: "SparseFiles",
				fs: fstest.Apply(
					fstest.CreateDir("/dir", 0o755),
					fstest.CreateRandomFile("/dir/file1", 7, 5, 0o644),
					createSparseFile("/dir/sparse1", 8, 0o644, 5, 1024*1024, 5),
					createSparseFile("/dir/sparse2", 9, 0o644, 0, 1024*1024),
					createSparseFile("/dir/sparse2", 10, 0o644, 0, 1024*1024*1024, 1024),
				),
				size: dirs(2) + align(5)*3 + align(1024),
			},
		}...)
	}

	for i := range testCases {
		tc := testCases[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			t1 := t.TempDir()
			if err := tc.fs.Apply(t1); err != nil {
				t.Fatal("Failed to apply base filesystem:", err)
			}

			usage, err := DiskUsage(context.Background(), t1)
			if err != nil {
				t.Fatal(err)
			}
			if usage.Size != tc.size {
				t.Fatalf("Wrong usage size %d, expected %d", usage.Size, tc.size)
			}
			if usage.Incomplete {
				t.Fatalf("usage of a readable tree must be complete, skipped: %v", usage.Skipped)
			}
			if len(usage.Skipped) != 0 {
				t.Fatalf("usage of a readable tree must not skip paths: %v", usage.Skipped)
			}

			du, err := duCheck(t1)
			if err != nil && err != errNotImplemented {
				t.Fatal("Failed calling du:", err)
			}
			if err == nil && usage.Size != du {
				t.Fatalf("Wrong usage size %d, du reported %d", usage.Size, du)
			}
		})
	}
}

func TestUsageHardlinkAcrossRoots(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hard links are not deduplicated on windows")
	}
	t.Parallel()

	align, dirs, err := getTmpAlign(t)
	if err != nil {
		t.Fatal(err)
	}

	// Two roots sharing one hard-linked file: the inode is counted once no
	// matter how many roots (or paths) reach it.
	base := t.TempDir()
	src := filepath.Join(base, "src")
	dst := filepath.Join(base, "dst")
	if err := fstest.CreateDir("/src", 0o755).Apply(base); err != nil {
		t.Fatal(err)
	}
	if err := fstest.CreateDir("/dst", 0o755).Apply(base); err != nil {
		t.Fatal(err)
	}
	if err := fstest.CreateRandomFile("/src/file", 21, 60*1024, 0o644).Apply(base); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(src, "file"), filepath.Join(dst, "link")); err != nil {
		t.Fatal(err)
	}

	usage, err := DiskUsage(context.Background(), src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if want := dirs(2) + align(60*1024); usage.Size != want {
		t.Fatalf("hard link counted more than once: usage size %d, expected %d", usage.Size, want)
	}
	if usage.Inodes != 3 {
		t.Fatalf("expected 3 inodes (2 dirs + 1 file), got %d", usage.Inodes)
	}
}

func TestUsageSkipsUnreadableDirectory(t *testing.T) {
	skipIfPermissionBypassed(t)
	t.Parallel()

	build := func(noreadPerm os.FileMode) string {
		root := t.TempDir()
		applier := fstest.Apply(
			fstest.CreateDir("/noread", noreadPerm),
			fstest.CreateDir("/readable", 0o755),
			fstest.CreateFile("/readable/file", []byte("ok"), 0o644),
			fstest.CreateFile("/top", []byte("top"), 0o644),
		)
		if err := applier.Apply(root); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "noread"), 0o755) })
		return root
	}

	root := build(0o000)
	control := build(0o755)

	usage, err := DiskUsage(context.Background(), root)
	if err != nil {
		t.Fatalf("unreadable subdirectory must not fail the walk: %v", err)
	}
	if !usage.Incomplete {
		t.Fatal("usage with an unreadable directory must be marked incomplete")
	}
	if usage.Complete() {
		t.Fatal("Complete() must report false for an incomplete usage")
	}

	skipped := usage.Skipped
	if len(skipped) != 1 || filepath.Base(skipped[0].Path) != "noread" {
		t.Fatalf("expected only /noread to be skipped, got %+v", skipped)
	}
	if !errors.Is(skipped[0].Reason, os.ErrPermission) {
		t.Fatalf("expected permission reason for /noread, got %v", skipped[0].Reason)
	}

	// The unreadable directory is empty in the control tree, so the
	// readable siblings must be accounted for identically.
	want, err := DiskUsage(context.Background(), control)
	if err != nil {
		t.Fatal(err)
	}
	if usage.Inodes != want.Inodes {
		t.Fatalf("readable siblings were not accounted for: got %d inodes, want %d", usage.Inodes, want.Inodes)
	}
	if usage.Size != want.Size {
		t.Fatalf("readable siblings were not accounted for: got size %d, want %d", usage.Size, want.Size)
	}
}

func TestUsageCancellation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for i := 0; i < 8; i++ {
		dir := filepath.Join(root, fmt.Sprintf("dir%d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 32; j++ {
			name := filepath.Join(dir, fmt.Sprintf("file%d", j))
			if err := os.WriteFile(name, []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	usage, err := DiskUsage(ctx, root)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !usage.Incomplete {
		t.Fatal("a cancelled walk must return an incomplete usage")
	}
	if usage.Complete() {
		t.Fatal("Complete() must report false for a cancelled walk")
	}
}

// TestUsageCancellationPropagates checks cancellation is observed while
// reading a directory and while processing its entries, not only once the
// whole directory has been walked.
func TestUsageCancellationPropagates(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for i := 0; i < 4*readDirBatchSize; i++ {
		name := filepath.Join(root, fmt.Sprintf("file%05d", i))
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	w := newUsageWalk(ctx)
	if _, err := w.readDir(root); !errors.Is(err, context.Canceled) {
		t.Fatalf("readDir must observe cancellation, got %v", err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.walkEntries(root, entries); !errors.Is(err, context.Canceled) {
		t.Fatalf("walkEntries must observe cancellation, got %v", err)
	}
}

// TestIncompleteUsageDoesNotReplaceTotal demonstrates the contract an
// incomplete usage imposes on callers that cache a layer total: only a
// complete result may overwrite the last successful one.
func TestIncompleteUsageDoesNotReplaceTotal(t *testing.T) {
	skipIfPermissionBypassed(t)
	t.Parallel()

	root := t.TempDir()
	if err := fstest.Apply(
		fstest.CreateDir("/noread", 0o000),
		fstest.CreateFile("/file", []byte("payload"), 0o644),
	).Apply(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "noread"), 0o755) })

	// Pretend a previous full scan produced this total.
	lastSuccessful := int64(4096)

	usage, err := DiskUsage(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if usage.Complete() {
		t.Fatal("expected the walk to be incomplete")
	}

	total := lastSuccessful
	if usage.Complete() {
		total = usage.Size
	}
	if total != lastSuccessful {
		t.Fatalf("an incomplete usage replaced the last successful total with %d", total)
	}
}

func TestHandleWalkError(t *testing.T) {
	t.Parallel()

	root := filepath.Join("root")
	missing := filepath.Join(root, "removed")
	notExistErr := &os.PathError{Op: "lstat", Path: missing, Err: os.ErrNotExist}

	if err := handleWalkError(root, missing, notExistErr); err != nil {
		t.Fatalf("expected missing child to be ignored, got %v", err)
	}
	if err := handleWalkError(root, root, notExistErr); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing root error, got %v", err)
	}

	permissionErr := &os.PathError{Op: "open", Path: missing, Err: os.ErrPermission}
	if err := handleWalkError(root, missing, permissionErr); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission error, got %v", err)
	}
}

// createSparseFile creates a sparse file filled with random
// bytes for data parts
// The parse alternate data length, hole length, data length, ....
// To start a file as sparse, give an initial data length of 0
func createSparseFile(name string, seed int64, perm os.FileMode, parts ...int64) fstest.Applier {
	return sparseFile{
		name:  name,
		seed:  seed,
		parts: parts,
		perm:  perm,
	}
}

type sparseFile struct {
	name  string
	seed  int64
	parts []int64
	perm  os.FileMode
}

func (sf sparseFile) Apply(root string) (retErr error) {
	fullPath := filepath.Join(root, sf.name)
	f, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, sf.perm)
	if err != nil {
		return err
	}
	defer func() {
		err := f.Close()
		if err != nil && retErr == nil {
			retErr = err
		}
	}()

	rr := rand.New(rand.NewSource(sf.seed))

	parts := sf.parts
	for len(parts) > 0 {
		// Write content
		if parts[0] > 0 {
			_, err = io.Copy(f, io.LimitReader(rr, parts[0]))
			if err != nil {
				return err
			}
		}
		parts = parts[1:]

		if len(parts) > 0 {
			if parts[0] != 0 {
				f.Seek(parts[0], io.SeekCurrent)
			}
			parts = parts[1:]
		}
	}
	return os.Chmod(fullPath, sf.perm)
}
