//go:build !linux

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

// defaultMtimeGranularity reports nanosecond precision on platforms
// without a statx(2) equivalent. Archive truncation (a zero nanosecond
// component) is still detected by sameModTime directly, preserving the
// historical sameFsTime behavior.
func defaultMtimeGranularity(_ string) time.Duration {
	return time.Nanosecond
}

// legacyMtimeGranularity is the granularity assumed for a truncated
// (zero nanosecond) timestamp when no real filesystem precision is
// available.
const legacyMtimeGranularity = time.Second
