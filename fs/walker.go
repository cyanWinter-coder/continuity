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
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// pathWalk traverses root in deterministic lexical order and emits one
// currentPath per path entry on pathC.
//
// Traversal and inode identity are kept separate: the walker only enumerates
// directory entries and Lstat()s them, while an inodeGraph records each
// non-symlink inode once and gives hard links a stable reference to the first
// path at which their inode was seen.
//
// Symbolic links are never followed. A link is reported as its own entry via
// Lstat, so a symlink loop cannot make the walk recurse, and a link pointing
// outside of root (or at a missing target) can never escape the traversal.
//
// Non-fatal traversal errors (an unreadable directory, a failed Lstat) are
// emitted on the same channel as diagnostics in path order instead of
// aborting the walk, leaving the remaining paths still enumerable. Only
// context cancellation and the inability to open the root stop the walk.
func pathWalk(ctx context.Context, root string, pathC chan<- *currentPath) error {
	w := &treeWalker{
		ctx:    ctx,
		root:   root,
		pathC:  pathC,
		inodes: newInodeGraph(),
	}

	rootInfo, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("failed to stat walk root %q: %w", root, err)
	}
	if !rootInfo.IsDir() {
		return fmt.Errorf("walk root %q is not a directory", root)
	}

	return w.walkDir(string(os.PathSeparator), root)
}

type treeWalker struct {
	ctx    context.Context
	root   string
	pathC  chan<- *currentPath
	inodes *inodeGraph
}

// walkDir enumerates relPath, which is the root-relative path beginning with
// a separator. fullPath is its location on disk.
func (w *treeWalker) walkDir(relPath, fullPath string) error {
	entries, err := os.ReadDir(fullPath)
	if err != nil {
		// The directory itself cannot be read: report it with a locatable
		// diagnostic and keep walking its siblings. Its children are not
		// enumerable, so descent stops here.
		return w.emit(&currentPath{
			path:     relPath,
			fullPath: fullPath,
			err:      fmt.Errorf("failed to read directory %q: %w", fullPath, err),
		})
	}

	// os.ReadDir already sorts entries by filename, but sort explicitly so
	// the emitted order does not depend on any underlying read order.
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	for _, entry := range entries {
		if err := w.ctx.Err(); err != nil {
			return err
		}

		childRelPath := filepath.Join(relPath, entry.Name())
		childFullPath := filepath.Join(fullPath, entry.Name())

		info, err := entry.Info()
		if err != nil {
			// DirEntry.Info may fail for entries that disappear between
			// enumeration and stat. Re-stat through Lstat for a consistent
			// non-following lookup and a better error.
			info, err = os.Lstat(childFullPath)
		}
		if err != nil {
			if err := w.emit(&currentPath{
				path:     childRelPath,
				fullPath: childFullPath,
				err:      fmt.Errorf("failed to stat %q: %w", childFullPath, err),
			}); err != nil {
				return err
			}
			continue
		}

		// Record the inode before emitting so the hard link reference is
		// stable regardless of how many paths resolve to it.
		source, linked := w.inodes.lookup(childRelPath, info)
		cp := &currentPath{
			path:       childRelPath,
			f:          info,
			fullPath:   childFullPath,
			linkSource: source,
		}
		if err := w.emit(cp); err != nil {
			return err
		}

		// Only descend into directories. Symlinks are intentionally not
		// followed, and an inode already visited through another path (for
		// example a bind-mounted or hard-linked directory) is not traversed
		// again.
		if !info.IsDir() || linked {
			continue
		}
		if err := w.walkDir(childRelPath, childFullPath); err != nil {
			return err
		}
	}
	return nil
}

func (w *treeWalker) emit(cp *currentPath) error {
	select {
	case <-w.ctx.Done():
		return w.ctx.Err()
	case w.pathC <- cp:
		return nil
	}
}
