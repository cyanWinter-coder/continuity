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
	"time"

	"github.com/containerd/continuity/fs/fstest"
)

// currentPathFor builds a currentPath entry as the double-walk diff
// would, using Lstat so symbolic links are never resolved.
func currentPathFor(t *testing.T, root, name string) *currentPath {
	t.Helper()
	full := filepath.Join(root, name)
	fi, err := os.Lstat(full)
	if err != nil {
		t.Fatal(err)
	}
	return &currentPath{path: name, f: fi, fullPath: full}
}

func TestSameFileSymlinkTruncatedTime(t *testing.T) {
	truncated := time.Unix(1000, 0)

	d1 := t.TempDir()
	d2 := t.TempDir()
	a := fstest.Apply(
		fstest.Symlink("target", "/link"),
		fstest.Lchtimes("/link", truncated, truncated),
	)
	if err := a.Apply(d1); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(d2); err != nil {
		t.Fatal(err)
	}

	same, err := sameFile(currentPathFor(t, d1, "/link"), currentPathFor(t, d2, "/link"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !same {
		t.Fatal("symlinks with equal targets and truncated mtimes must compare equal")
	}
}

func TestSameFileSymlinkPreciseTime(t *testing.T) {
	precise := time.Unix(1000, 42)

	d1 := t.TempDir()
	d2 := t.TempDir()
	a := fstest.Apply(
		fstest.Symlink("target", "/link"),
		fstest.Lchtimes("/link", precise, precise),
	)
	if err := a.Apply(d1); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(d2); err != nil {
		t.Fatal(err)
	}

	same, err := sameFile(currentPathFor(t, d1, "/link"), currentPathFor(t, d2, "/link"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !same {
		t.Fatal("symlinks with equal targets and identical precise mtimes must compare equal")
	}
}

func TestSameFileSymlinkDifferentTarget(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()

	if err := fstest.Apply(fstest.Symlink("one", "/link")).Apply(d1); err != nil {
		t.Fatal(err)
	}
	if err := fstest.Apply(fstest.Symlink("two", "/link")).Apply(d2); err != nil {
		t.Fatal(err)
	}

	same, err := sameFile(currentPathFor(t, d1, "/link"), currentPathFor(t, d2, "/link"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if same {
		t.Fatal("symlinks pointing at different targets must not compare equal")
	}
}
