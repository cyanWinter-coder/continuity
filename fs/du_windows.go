//go:build windows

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
	"os"
)

// account adds the apparent size of fi to the walk's total. Windows has no
// inode equivalent to deduplicate hard links by, so every path is counted.
func (w *usageWalk) account(_ string, fi os.FileInfo) error {
	w.usage.Size += fi.Size()
	return nil
}

func diffUsage(ctx context.Context, a, b string) (Usage, error) {
	w := newUsageWalk(ctx)

	err := Changes(ctx, a, b, func(kind ChangeKind, path string, fi os.FileInfo, err error) error {
		if err != nil {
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
