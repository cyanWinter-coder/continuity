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
	"io"
	"os"
	"path/filepath"
	"sort"
)

// readDirBatchSize is the number of directory entries read per ReadDir call.
// Reading in batches lets cancellation be observed while a large directory is
// being listed instead of after it has been read in full.
const readDirBatchSize = 128

func handleWalkError(root, path string, err error) error {
	if err != nil && path != root && os.IsNotExist(err) {
		return nil
	}
	return err
}

// inode identifies an inode by the device holding it and its number. The
// device keeps inodes from different filesystems, such as bind mounts nested
// under the same root, from colliding.
type inode struct {
	// TODO(stevvooe): Can probably reduce memory usage by not tracking
	// device, but we can leave this right for now.
	dev, ino uint64
}

// SkippedPath describes a path that could not be accounted for during a usage
// walk and the reason it was skipped.
type SkippedPath struct {
	// Path is the path, as it was reported by the walk, that could not be
	// read.
	Path string
	// Reason is the error that prevented the path from being traversed. It
	// typically wraps [os.ErrPermission].
	Reason error
}

// Usage of disk information
type Usage struct {
	Inodes int64
	Size   int64

	// Incomplete reports that the walk did not cover every entry under the
	// roots. It is set when traversal was cancelled or when one or more
	// paths had to be skipped, and the accompanying Skipped entries describe
	// the paths that were not read.
	//
	// The numbers in an incomplete Usage are a lower bound, not a full
	// accounting. Callers that cache or publish usage totals must not
	// replace a previously successful total with an incomplete one.
	Incomplete bool

	// Skipped contains the paths that could not be read, with the reason
	// each was left out. It is empty for a complete walk.
	Skipped []SkippedPath
}

// Complete reports whether the usage accounts for every entry under the
// walked roots. An incomplete usage must not be used to overwrite a
// previously successful total.
func (u Usage) Complete() bool {
	return !u.Incomplete
}

// DiskUsage counts the number of inodes and disk usage for the resources under
// path.
//
// Hard links and other paths that resolve to the same device and inode are
// counted once. Unreadable subdirectories are skipped and reported in the
// returned Usage, which is then marked incomplete; the walk continues with
// the remaining entries. If ctx is cancelled the walk stops as soon as the
// cancellation is observed, the partial result is marked incomplete, and
// ctx.Err() is returned.
func DiskUsage(ctx context.Context, roots ...string) (Usage, error) {
	return diskUsage(ctx, roots...)
}

// DiffUsage counts the numbers of inodes and disk usage in the
// diff between the 2 directories. The first path is intended
// as the base directory and the second as the changed directory.
//
// As with DiskUsage, an interrupted or partial walk returns an incomplete
// Usage.
func DiffUsage(ctx context.Context, a, b string) (Usage, error) {
	return diffUsage(ctx, a, b)
}

// usageWalk accumulates usage while traversing roots, keeping the traversal
// bookkeeping separate from the platform specific accounting performed by
// add.
type usageWalk struct {
	ctx  context.Context
	root string

	// inodes records the inodes already accounted for on platforms that can
	// identify them, so a hard link reached through several paths is counted
	// once.
	inodes map[inode]struct{}

	usage Usage
}

// diskUsage walks each root in turn, sharing inode accounting across roots so
// that a hard link reached from two roots is only counted once.
func diskUsage(ctx context.Context, roots ...string) (Usage, error) {
	w := newUsageWalk(ctx)
	for _, root := range roots {
		w.root = root
		if err := w.walkRoot(root); err != nil {
			w.usage.Incomplete = true
			return w.usage, err
		}
	}
	return w.usage, nil
}

func newUsageWalk(ctx context.Context) *usageWalk {
	return &usageWalk{
		ctx:    ctx,
		inodes: make(map[inode]struct{}),
	}
}

// walkRoot accounts for root itself and then descends into it. Errors on the
// root, including a missing or unreadable one, stop the walk: unlike a
// descendant that disappears or cannot be read, they mean the requested
// accounting could not be attempted at all.
func (w *usageWalk) walkRoot(root string) error {
	fi, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if err := w.add(root, fi); err != nil {
		return err
	}
	if !fi.IsDir() {
		return nil
	}

	entries, err := w.readDir(root)
	if err != nil {
		if cerr := w.ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	return w.walkEntries(root, entries)
}

// walkDir descends into dir, which is always below the root. A directory that
// cannot be read is recorded as skipped and its siblings are still processed.
func (w *usageWalk) walkDir(dir string) error {
	entries, err := w.readDir(dir)
	if err != nil {
		if cerr := w.ctx.Err(); cerr != nil {
			return cerr
		}
		// A directory that disappeared between being listed and being
		// opened no longer contributes to the total.
		if handleWalkError(w.root, dir, err) == nil {
			return nil
		}
		w.skip(dir, err)
		return nil
	}
	return w.walkEntries(dir, entries)
}

func (w *usageWalk) walkEntries(dir string, entries []os.DirEntry) error {
	for _, entry := range entries {
		if err := w.ctx.Err(); err != nil {
			return err
		}

		path := filepath.Join(dir, entry.Name())

		// Lstat based info: symlinks are accounted as links and never
		// followed, matching filepath.Walk and keeping the walk inside
		// the root.
		fi, err := entry.Info()
		if err != nil {
			// The entry can vanish between enumeration and stat. It no
			// longer contributes to usage.
			if handleWalkError(w.root, path, err) == nil {
				continue
			}
			w.skip(path, err)
			continue
		}

		if err := w.add(path, fi); err != nil {
			return err
		}
		if fi.IsDir() {
			if err := w.walkDir(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// readDir lists name in batches so cancellation is observed while the
// directory is being read. Entries are sorted by name to keep the result
// deterministic regardless of the readdir order or batching.
func (w *usageWalk) readDir(name string) ([]os.DirEntry, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []os.DirEntry
	for {
		if err := w.ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := f.ReadDir(readDirBatchSize)
		entries = append(entries, batch...)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	return entries, nil
}

// add accounts for path exactly once per inode where the platform can
// identify inodes.
func (w *usageWalk) add(path string, fi os.FileInfo) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	return w.account(path, fi)
}

func (w *usageWalk) skip(path string, err error) {
	w.usage.Incomplete = true
	w.usage.Skipped = append(w.usage.Skipped, SkippedPath{Path: path, Reason: err})
}
