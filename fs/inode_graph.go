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

import "os"

// inodeKey uniquely identifies an inode within a single walked tree. The device
// number keeps inodes from different filesystems (for instance bind mounts
// nested under the root) from colliding.
type inodeKey struct {
	dev uint64
	ino uint64
}

// inodeGraph keeps the mapping between paths and inodes separate from the
// directory traversal. Each non-symlink inode is recorded the first time it is
// encountered; every subsequent path resolving to the same inode is a hard
// link whose stable reference is the path of the first occurrence.
//
// Symbolic links are deliberately excluded: they are path entries, not inode
// identities, and must never be coalesced with their targets.
type inodeGraph struct {
	// nodes maps an inode to the first path at which it was encountered.
	// The map records directories and regular (and other non-symlink) files
	// exactly once so traversal never processes the same inode twice.
	nodes map[inodeKey]string
}

func newInodeGraph() *inodeGraph {
	return &inodeGraph{nodes: make(map[inodeKey]string)}
}

// lookup records the path for the given file info. It returns the path of the
// first occurrence of the inode and whether the current path is a subsequent
// hard link to an already recorded inode. Symbolic links and file systems
// without inode information are always treated as distinct, first-seen
// entries.
func (g *inodeGraph) lookup(path string, f os.FileInfo) (source string, linked bool) {
	if f.Mode()&os.ModeSymlink != 0 {
		return "", false
	}

	key, ok := inodeKeyFromFileInfo(f)
	if !ok {
		return "", false
	}

	if source, ok = g.nodes[key]; ok {
		return source, true
	}
	g.nodes[key] = path
	return "", false
}
