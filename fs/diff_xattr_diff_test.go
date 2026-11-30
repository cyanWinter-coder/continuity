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
	"path/filepath"
	"testing"

	"github.com/containerd/continuity/fs/fstest"
	"github.com/containerd/continuity/sysx"
)

// applyFn is the unexported applier constructor used inside fstest;
// replicate the small adapter locally so the test can run arbitrary
// cleanup logic.
type testApplyFn func(root string) error

func (f testApplyFn) Apply(root string) error { return f(root) }

func TestDiffXAttrChanges(t *testing.T) {
	skipDiffTestOnWindows(t)

	base := fstest.Apply(
		fstest.CreateFile("/changed", []byte("same"), 0o644),
		fstest.SetXAttr("/changed", "user.color", "blue"),
		fstest.CreateFile("/removed", []byte("same"), 0o644),
		fstest.SetXAttr("/removed", "user.tmp", "1"),
		fstest.CreateFile("/added", []byte("same"), 0o644),
		fstest.CreateFile("/stable", []byte("same"), 0o644),
		fstest.SetXAttr("/stable", "user.k", "v"),
	)

	// Make sure user xattrs work at all.
	d := t.TempDir()
	if err := base.Apply(d); err != nil {
		if os.IsPermission(err) {
			t.Skipf("user xattrs not supported: %v", err)
		}
		t.Fatal(err)
	}

	diff := fstest.Apply(
		fstest.CreateFile("/changed", []byte("same"), 0o644),
		fstest.SetXAttr("/changed", "user.color", "red"),
		fstest.CreateFile("/removed", []byte("same"), 0o644),
		testApplyFn(func(root string) error {
			return sysx.LRemovexattr(filepath.Join(root, "/removed"), "user.tmp")
		}),
		fstest.CreateFile("/added", []byte("same"), 0o644),
		fstest.SetXAttr("/added", "user.new", "1"),
		fstest.CreateFile("/stable", []byte("same"), 0o644),
		fstest.SetXAttr("/stable", "user.k", "v"),
	)

	expected := []TestChange{
		Modify("/added"),
		Modify("/changed"),
		Modify("/removed"),
	}

	if err := testDiffWithBase(t, base, diff, expected); err != nil {
		t.Fatalf("xattr changes not detected: %+v", err)
	}
}

func TestDiffXAttrOrderInsensitive(t *testing.T) {
	skipDiffTestOnWindows(t)

	base := fstest.Apply(
		fstest.CreateFile("/f", []byte("same"), 0o644),
		fstest.SetXAttr("/f", "user.a", "1"),
		fstest.SetXAttr("/f", "user.b", "2"),
	)
	d := t.TempDir()
	if err := base.Apply(d); err != nil {
		if os.IsPermission(err) {
			t.Skipf("user xattrs not supported: %v", err)
		}
		t.Fatal(err)
	}

	// Same attribute set, applied in reverse order on the diff side.
	diff := fstest.Apply(
		fstest.CreateFile("/f", []byte("same"), 0o644),
		fstest.SetXAttr("/f", "user.b", "2"),
		fstest.SetXAttr("/f", "user.a", "1"),
	)

	if err := testDiffWithBase(t, base, diff, []TestChange{}); err != nil {
		t.Fatalf("identical xattr sets must not produce a change: %+v", err)
	}
}
