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
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

// randomSuffix returns an unpredictable suffix for reserved working paths,
// so concurrent or interrupted copies cannot collide.
func randomSuffix() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand only fails on a broken runtime; surface it rather
		// than falling back to guessable names.
		panic(fmt.Errorf("failed to read random bytes: %w", err))
	}
	return hex.EncodeToString(b[:])
}

// syncPath fsyncs a single already-published or temporary inode.
func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// copyLinkInfo applies entry metadata to a hard link. On Windows ownership
// and security descriptors are not shared the way POSIX inode metadata is,
// so the full metadata copy is appropriate.
func copyLinkInfo(fi os.FileInfo, name string) error {
	return copyFileInfo(fi, name, name)
}

// copyFileContent streams the full source contents into the open target.
func copyFileContent(tgt io.Writer, src io.Reader) (int64, error) {
	return io.Copy(tgt, src)
}
