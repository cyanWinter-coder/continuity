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
	"bytes"
	"errors"
	"fmt"
	"os"
	"sort"
	"syscall"

	"github.com/containerd/continuity/sysx"
	"golang.org/x/sys/unix"
)

// compareSysStat returns whether the stats are equivalent,
// whether the files are considered the same file, and
// an error
func compareSysStat(s1, s2 interface{}) (bool, error) {
	ls1, ok := s1.(*syscall.Stat_t)
	if !ok {
		return false, nil
	}
	ls2, ok := s2.(*syscall.Stat_t)
	if !ok {
		return false, nil
	}

	return ls1.Mode == ls2.Mode && ls1.Uid == ls2.Uid && ls1.Gid == ls2.Gid && ls1.Rdev == ls2.Rdev, nil
}

// xattrEntry is a single extended attribute name/value pair. A nil
// value and an empty value are distinct states: nil means the
// attribute does not exist while an empty byte slice is a valid
// zero-length xattr value.
type xattrEntry struct {
	name  string
	value []byte
}

// compareXAttrs compares the complete set of extended attributes of
// two filesystem entries, including attributes in the security
// namespace. The L* xattr syscalls are used so symbolic links are
// compared through their own attributes instead of being resolved.
//
// Attribute ordering reported by listxattr is filesystem dependent and
// must not be relied on, so both sets are sorted before comparison.
// Attributes present on only one side (including removed attributes)
// and differing values, including zero-length values, make the entries
// different.
//
// Filesystems which do not support extended attributes at all are
// treated as having empty attribute sets. When an attribute namespace
// cannot be read because the caller lacks permission, an error is
// returned naming the path and attribute rather than silently
// considering the entries equal: the comparison result cannot be
// trusted in that case.
func compareXAttrs(p1, p2 string) (bool, error) {
	a1, err := readXAttrSet(p1)
	if err != nil {
		return false, err
	}
	a2, err := readXAttrSet(p2)
	if err != nil {
		return false, err
	}
	return equalXAttrSets(a1, a2), nil
}

func readXAttrSet(path string) ([]xattrEntry, error) {
	names, err := sysx.LListxattr(path)
	if err != nil {
		if errors.Is(err, unix.ENOTSUP) {
			return nil, nil
		}
		if isXAttrPermissionError(err) {
			return nil, fmt.Errorf("failed to list xattrs on %s: permission denied: %w", path, err)
		}
		return nil, fmt.Errorf("failed to list xattrs on %s: %w", path, err)
	}

	sort.Strings(names)
	entries := make([]xattrEntry, 0, len(names))
	for _, name := range names {
		value, err := sysx.LGetxattr(path, name)
		if err != nil {
			if errors.Is(err, unix.ENOTSUP) || errors.Is(err, sysx.ENODATA) {
				// The attribute vanished between listing and reading
				// (ENODATA) or the namespace is unsupported: treat it
				// as absent rather than failing the whole comparison.
				continue
			}
			if isXAttrPermissionError(err) {
				return nil, fmt.Errorf("failed to get xattr %q on %s: permission denied: %w", name, path, err)
			}
			return nil, fmt.Errorf("failed to get xattr %q on %s: %w", name, path, err)
		}
		entries = append(entries, xattrEntry{name: name, value: value})
	}
	return entries, nil
}

// isXAttrPermissionError reports whether err indicates that the
// attribute (for instance one in the security or trusted namespaces)
// cannot be read by the calling process. Such failures must surface as
// diagnostics instead of being hidden by the comparison.
func isXAttrPermissionError(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || os.IsPermission(err)
}

func equalXAttrSets(a1, a2 []xattrEntry) bool {
	if len(a1) != len(a2) {
		return false
	}
	for i := range a1 {
		if a1[i].name != a2[i].name {
			return false
		}
		// bytes.Equal distinguishes an empty value from a missing one
		// because both entries are guaranteed to exist at this index.
		if !bytes.Equal(a1[i].value, a2[i].value) {
			return false
		}
	}
	return true
}

func isLinked(f os.FileInfo) bool {
	s, ok := f.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return !f.IsDir() && s.Nlink > 1
}
