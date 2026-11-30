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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/containerd/continuity/sysx"
	"golang.org/x/sys/unix"
)

// requireUserXAttr skips the test when the temp filesystem does not
// support user.* extended attributes.
func requireUserXAttr(t *testing.T, path string) {
	t.Helper()
	if err := sysx.LSetxattr(path, "user.probe", []byte("x"), 0); err != nil {
		t.Skipf("user xattrs not supported on %s: %v", path, err)
	}
	if err := sysx.LRemovexattr(path, "user.probe"); err != nil {
		t.Fatalf("cleanup probe xattr: %v", err)
	}
}

func xattrPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	requireUserXAttr(t, p)
	return p
}

func TestCompareXAttrsEqual(t *testing.T) {
	p1 := xattrPath(t)
	p2 := xattrPath(t)

	// Apply the same attribute set in different orders to prove that
	// comparison is based on the sorted set, not listxattr ordering.
	for _, attr := range []struct{ name, value string }{
		{"user.zeta", "1"},
		{"user.alpha", "2"},
		{"user.mid", "three"},
	} {
		if err := sysx.LSetxattr(p1, attr.name, []byte(attr.value), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, attr := range []struct{ name, value string }{
		{"user.alpha", "2"},
		{"user.mid", "three"},
		{"user.zeta", "1"},
	} {
		if err := sysx.LSetxattr(p2, attr.name, []byte(attr.value), 0); err != nil {
			t.Fatal(err)
		}
	}

	eq, err := compareXAttrs(p1, p2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !eq {
		t.Fatal("identical xattr sets should compare equal regardless of order")
	}
}

func TestCompareXAttrsValueDifference(t *testing.T) {
	p1 := xattrPath(t)
	p2 := xattrPath(t)

	if err := sysx.LSetxattr(p1, "user.k", []byte("a"), 0); err != nil {
		t.Fatal(err)
	}
	if err := sysx.LSetxattr(p2, "user.k", []byte("b"), 0); err != nil {
		t.Fatal(err)
	}

	eq, err := compareXAttrs(p1, p2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eq {
		t.Fatal("different xattr values should not compare equal")
	}
}

func TestCompareXAttrsEmptyValue(t *testing.T) {
	p1 := xattrPath(t)
	p2 := xattrPath(t)

	if err := sysx.LSetxattr(p1, "user.empty", []byte{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := sysx.LSetxattr(p2, "user.empty", []byte{}, 0); err != nil {
		t.Fatal(err)
	}

	eq, err := compareXAttrs(p1, p2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !eq {
		t.Fatal("matching zero-length xattr values should compare equal")
	}

	// An empty value on one side versus a non-empty value on the other
	// is still a difference.
	if err := sysx.LSetxattr(p2, "user.empty", []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	if eq, err := compareXAttrs(p1, p2); err != nil || eq {
		t.Fatalf("empty vs non-empty value must differ, got eq=%v err=%v", eq, err)
	}
}

func TestCompareXAttrsRemoval(t *testing.T) {
	p1 := xattrPath(t)
	p2 := xattrPath(t)

	if err := sysx.LSetxattr(p1, "user.keep", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	if err := sysx.LSetxattr(p1, "user.gone", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	if err := sysx.LSetxattr(p2, "user.keep", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	// user.gone intentionally absent on p2 (attribute deletion).

	eq, err := compareXAttrs(p1, p2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eq {
		t.Fatal("an xattr present on only one side must not compare equal")
	}
}

func TestCompareXAttrsEmptySets(t *testing.T) {
	p1 := xattrPath(t)
	p2 := xattrPath(t)

	eq, err := compareXAttrs(p1, p2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !eq {
		t.Fatal("two files without xattrs should compare equal")
	}
}

// TestReadXAttrSetErrorIncludesPath makes sure a failure to read
// attributes is reported with the offending path instead of being
// swallowed, so callers can tell which entry and metadata field caused
// the comparison to fail.
func TestReadXAttrSetErrorIncludesPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	_, err := readXAttrSet(missing)
	if err == nil {
		t.Fatal("expected an error reading xattrs of a nonexistent path")
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("error %q must name the path %q", err.Error(), missing)
	}
	if !strings.Contains(err.Error(), "xattr") {
		t.Fatalf("error %q must identify the xattr metadata field", err.Error())
	}
}

// TestIsXAttrPermissionError pins the classification that drives the
// permission diagnostics. A security or trusted namespace that cannot
// be read must surface as an error rather than be treated as equality,
// while ENODATA (attribute absent, which unprivileged reads of
// security.* also return on many filesystems) remains a normal
// not-present result.
func TestIsXAttrPermissionError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"eperm", unix.EPERM, true},
		{"eacces", unix.EACCES, true},
		{"wrapped eperm", fmt.Errorf("get xattr: %w", unix.EPERM), true},
		{"path error eperm", &os.PathError{Op: "getxattr", Path: "/x", Err: unix.EPERM}, true},
		{"enodata is absence", sysx.ENODATA, false},
		{"enotsup is absence", unix.ENOTSUP, false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isXAttrPermissionError(tc.err); got != tc.want {
				t.Fatalf("isXAttrPermissionError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
