//go:build linux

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
	"time"

	"golang.org/x/sys/unix"
)

// statxMtimeNsec reports that the filesystem stores mtime with
// sub-second precision. It is defined locally because
// golang.org/x/sys v0.26 does not yet expose it (STATX_MTIME_NSEC,
// introduced together with the fine-grained timestamp feature in
// Linux 6.1).
const statxMtimeNsec = 0x2000

// defaultMtimeGranularity reports the mtime precision of the
// filesystem storing path using statx(2).
//
// On a kernel that honors the STATX_MTIME_NSEC mask, statx makes an
// explicit per-filesystem statement: the bit is set for nanosecond
// capable filesystems and left clear (with STATX_MTIME still set) for
// coarse ones, so a clear bit means genuine coarse storage and the
// timestamps are normalized accordingly.
//
// Some kernels report a recent version but never return the bit (for
// example WSL2); fineGrainedTimestampMasksSupported detects that by
// observing an actual statx response on a file known to carry a
// sub-second mtime. When the bit is unsupported a clear bit carries no
// precision information, nanosecond precision is assumed, and archive
// truncation continues to be detected by sameModTime's zero-nanosecond
// rule, preserving the historical behavior. The observed nanosecond
// value alone is never used to infer precision, because a whole-second
// mtime on a nanosecond capable filesystem is indistinguishable from a
// coarse timestamp and normally means archive truncation.
func defaultMtimeGranularity(path string) time.Duration {
	if !fineGrainedTimestampMasksSupported {
		return time.Nanosecond
	}

	var st unix.Statx_t
	// Entries come from an Lstat walk, so AT_SYMLINK_NOFOLLOW keeps
	// symbolic links from being resolved to their targets. flags 0 is
	// AT_STATX_SYNC_AS_STAT: behave like a regular stat without forcing
	// a remote sync.
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MTIME, &st)
	if err != nil || st.Mask&unix.STATX_MTIME == 0 {
		return time.Nanosecond
	}
	if st.Mask&statxMtimeNsec != 0 {
		return time.Nanosecond
	}
	return legacyMtimeGranularity
}

// fineGrainedTimestampMasksSupported reports whether this kernel
// actually surfaces the STATX_MTIME_NSEC bit. It is determined once by
// creating a temporary file with a non-zero nanosecond mtime and
// checking whether statx reports that precision. A kernel that never
// sets the bit (older kernels, or environments such as WSL2 that do
// not implement the mask) leaves this false, so the legacy
// zero-nanosecond truncation heuristic stays in effect.
var fineGrainedTimestampMasksSupported = probeFineGrainedTimestampMasks()

func probeFineGrainedTimestampMasks() bool {
	dir, err := os.MkdirTemp("", "continuity-statx-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)

	p := dir + "/probe"
	f, err := os.Create(p)
	if err != nil {
		return false
	}
	if err := f.Close(); err != nil {
		return false
	}

	mt := time.Unix(1_700_000_000, 123_456_789)
	times := [2]unix.Timespec{
		unix.NsecToTimespec(mt.UnixNano()),
		unix.NsecToTimespec(mt.UnixNano()),
	}
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, p, times[:], 0); err != nil {
		return false
	}

	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, p, 0, unix.STATX_MTIME, &st); err != nil {
		return false
	}
	// Require both the capability bit and a preserved sub-second value
	// so the probe cannot be fooled by a kernel that echoes the bit
	// without actually storing nanosecond timestamps.
	return st.Mask&statxMtimeNsec != 0 && st.Mtime.Nsec != 0
}

// legacyMtimeGranularity is the granularity used when statx explicitly
// reports coarse mtime storage on a fine-grained capable kernel.
const legacyMtimeGranularity = time.Second
