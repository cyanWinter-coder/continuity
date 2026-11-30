//go:build !windows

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
	"syscall"
)

// blocksUnitSize is the unit used by `st_blocks` in `stat` in bytes.
// See https://man7.org/linux/man-pages/man2/stat.2.html
//
//	st_blocks
//	  This field indicates the number of blocks allocated to the
//	  file, in 512-byte units.  (This may be smaller than
//	  st_size/512 when the file has holes.)
const blocksUnitSize = 512

func newInode(stat *syscall.Stat_t) inode {
	return inode{
		dev: uint64(stat.Dev), //nolint: unconvert // dev is uint32 on darwin/bsd, uint64 on linux/solaris/freebsd
		ino: uint64(stat.Ino), //nolint: unconvert // ino is uint32 on bsd, uint64 on darwin/linux/solaris/freebsd
	}
}

func fileInfoStat(path string, fi os.FileInfo) (*syscall.Stat_t, error) {
	sys := fi.Sys()
	stat, ok := sys.(*syscall.Stat_t)
	if !ok || stat == nil {
		return nil, fmt.Errorf("failed to get stat for %q: expected *syscall.Stat_t, got %T", path, sys)
	}

	return stat, nil
}

// account adds fi to the walk's total unless its inode was already accounted
// for. st_blocks is used rather than st_size so the space actually allocated
// to sparse files is counted.
func (w *usageWalk) account(path string, fi os.FileInfo) error {
	stat, err := fileInfoStat(path, fi)
	if err != nil {
		return err
	}
	inoKey := newInode(stat)
	if _, ok := w.inodes[inoKey]; ok {
		return nil
	}
	w.inodes[inoKey] = struct{}{}
	w.usage.Size += stat.Blocks * blocksUnitSize
	w.usage.Inodes++
	return nil
}

func diffUsage(ctx context.Context, a, b string) (Usage, error) {
	w := newUsageWalk(ctx)

	err := Changes(ctx, a, b, func(kind ChangeKind, path string, fi os.FileInfo, err error) error {
		if err != nil {
			// A path that could not be traversed cannot be compared; it
			// contributes no usage but its absence is recorded so the
			// result is not mistaken for a complete accounting.
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			w.skip(path, err)
			return nil
		}

		if kind != ChangeKindAdd && kind != ChangeKindModify {
			return nil
		}
		return w.account(path, fi)
	})
	if err != nil {
		w.usage.Incomplete = true
		return w.usage, err
	}
	return w.usage, nil
}
