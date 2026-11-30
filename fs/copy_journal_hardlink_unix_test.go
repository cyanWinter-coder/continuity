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
	"os"
	"syscall"
	"testing"
)

// assertHardlinkIdentity verifies two paths reference the same inode, i.e.
// the hard link was actually preserved rather than re-copying the bytes.
func assertHardlinkIdentity(t *testing.T, a, b string) {
	t.Helper()
	ia, err := os.Lstat(a)
	if err != nil {
		t.Fatal(err)
	}
	ib, err := os.Lstat(b)
	if err != nil {
		t.Fatal(err)
	}
	sa := ia.Sys().(*syscall.Stat_t)
	sb := ib.Sys().(*syscall.Stat_t)
	if sa.Ino != sb.Ino {
		t.Fatalf("hard link not preserved: %s (ino=%d) and %s (ino=%d) differ", a, sa.Ino, b, sb.Ino)
	}
}
