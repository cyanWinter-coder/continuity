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

import "time"

// Gnu tar and the go tar writer don't have sub-second mtime
// precision, which is problematic when we apply changes via tar
// files, we handle this by comparing for exact times, *or* same
// second count and either a or b having exactly 0 nanoseconds
func sameFsTime(a, b time.Time) bool {
	return a.Equal(b) ||
		(a.Unix() == b.Unix() &&
			(a.Nanosecond() == 0 || b.Nanosecond() == 0))
}

// mtimeGranularity returns the granularity at which the filesystem
// storing the file at path records modification times. It is used to
// normalize timestamps before comparing files that live on different
// filesystems, so that precision differences (for example a nanosecond
// capable source copied onto a filesystem which stores mtimes with
// second or millisecond granularity) are not reported as content
// changes.
func mtimeGranularity(path string) time.Duration {
	return defaultMtimeGranularity(path)
}

// sameModTime reports whether two modification times represent the
// same timestamp after normalizing both to the granularity supported
// by the filesystems they were read from. The returned needContent
// value is true when the timestamps match but the filesystem granularity
// or timestamp truncation makes them unreliable, in which case the
// caller must compare the actual content (or symlink target) rather
// than rely on the timestamp alone.
//
// Two truncation scenarios are distinguished:
//   - At least one filesystem stores mtimes with coarse granularity
//     (reported through g1/g2). Both timestamps are truncated to that
//     granularity and, when they match, the content is compared. This
//     avoids false differences when a nanosecond capable source is
//     copied onto a coarser filesystem.
//   - Both filesystems are nanosecond capable. A zero nanosecond
//     component is treated as archive truncation (for example tar):
//     when both sides are truncated the content is compared, while a
//     truncation on only one side is reported as a modification.
func sameModTime(t1, t2 time.Time, g1, g2 time.Duration) (same, needContent bool) {
	granularity := g1
	if g2 > granularity {
		granularity = g2
	}

	if !truncateModTime(t1, granularity).Equal(truncateModTime(t2, granularity)) {
		return false, false
	}

	if granularity > time.Nanosecond {
		// At least one filesystem lacks nanosecond precision: the
		// matching, normalized timestamps may hide an in-window
		// modification, so verify the content.
		return true, true
	}

	switch {
	case t1.Nanosecond() == 0 && t2.Nanosecond() == 0:
		// Both timestamps were truncated by an archive: verify content.
		return true, true
	case t1.Nanosecond() == 0 || t2.Nanosecond() == 0:
		// One-sided archive truncation on nanosecond capable
		// filesystems is treated as a genuine modification, even when
		// the content happens to be unchanged.
		return false, false
	default:
		// Precise timestamps agree; no content comparison needed.
		return true, false
	}
}

func truncateModTime(t time.Time, granularity time.Duration) time.Time {
	if granularity <= time.Nanosecond {
		return t
	}
	n := t.UnixNano()
	if r := n % int64(granularity); r != 0 {
		n -= r
	}
	return time.Unix(0, n)
}
