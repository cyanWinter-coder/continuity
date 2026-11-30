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
	"testing"
	"time"
)

func TestTruncateModTime(t *testing.T) {
	base := time.Unix(1000, 123456789)
	for _, tc := range []struct {
		name        string
		granularity time.Duration
		want        time.Time
	}{
		{"nanosecond", time.Nanosecond, time.Unix(1000, 123456789)},
		{"microsecond", time.Microsecond, time.Unix(1000, 123456000)},
		{"millisecond", time.Millisecond, time.Unix(1000, 123000000)},
		{"second", time.Second, time.Unix(1000, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := truncateModTime(base, tc.granularity); !got.Equal(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSameModTime(t *testing.T) {
	sec := time.Unix(1000, 0)
	nsA := time.Unix(1000, 100)
	nsB := time.Unix(1000, 200)
	msA := time.Unix(1000, 100*int64(time.Millisecond))
	msB := time.Unix(1000, 100*int64(time.Millisecond)+500) // same millisecond window

	for _, tc := range []struct {
		name            string
		t1, t2          time.Time
		g1, g2          time.Duration
		wantSame        bool
		wantNeedContent bool
	}{
		{
			name: "exact nanosecond match",
			t1:   nsA, t2: nsA,
			g1: time.Nanosecond, g2: time.Nanosecond,
			wantSame: true, wantNeedContent: false,
		},
		{
			name: "nanosecond mismatch",
			t1:   nsA, t2: nsB,
			g1: time.Nanosecond, g2: time.Nanosecond,
			wantSame: false, wantNeedContent: false,
		},
		{
			name: "both archive truncated, same second",
			t1:   sec, t2: sec,
			g1: time.Nanosecond, g2: time.Nanosecond,
			wantSame: true, wantNeedContent: true,
		},
		{
			name: "one sided archive truncation is a modification",
			t1:   sec, t2: nsA,
			g1: time.Nanosecond, g2: time.Nanosecond,
			wantSame: false, wantNeedContent: false,
		},
		{
			name: "coarse fs hides nanosecond difference",
			t1:   msA, t2: msB,
			g1: time.Nanosecond, g2: time.Millisecond,
			wantSame: true, wantNeedContent: true,
		},
		{
			name: "coarse fs different windows",
			t1:   msA, t2: time.Unix(1000, 200*int64(time.Millisecond)),
			g1: time.Nanosecond, g2: time.Millisecond,
			wantSame: false, wantNeedContent: false,
		},
		{
			name: "both second granularity nanoseconds ignored",
			t1:   time.Unix(1000, 999), t2: time.Unix(1000, 1),
			g1: time.Second, g2: time.Second,
			wantSame: true, wantNeedContent: true,
		},
		{
			name: "different seconds",
			t1:   sec, t2: time.Unix(1001, 0),
			g1: time.Nanosecond, g2: time.Nanosecond,
			wantSame: false, wantNeedContent: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotSame, gotNeed := sameModTime(tc.t1, tc.t2, tc.g1, tc.g2)
			if gotSame != tc.wantSame || gotNeed != tc.wantNeedContent {
				t.Fatalf("sameModTime = (%v, %v), want (%v, %v)",
					gotSame, gotNeed, tc.wantSame, tc.wantNeedContent)
			}
		})
	}
}
