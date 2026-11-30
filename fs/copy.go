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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/containerd/log"
)

// XAttrErrorHandler transform a non-nil xattr error.
// Return nil to ignore an error.
// xattrKey can be empty for listxattr operation.
type XAttrErrorHandler func(dst, src, xattrKey string, err error) error

type copyDirOpts struct {
	xeh XAttrErrorHandler
	// xex contains a set of xattrs to exclude when copying
	xex      map[string]struct{}
	fileSync bool
	dirSync  bool
}

type CopyDirOpt func(*copyDirOpts) error

// WithXAttrErrorHandler allows specifying XAttrErrorHandler
// If nil XAttrErrorHandler is specified (default), CopyDir stops
// on a non-nil xattr error.
func WithXAttrErrorHandler(xeh XAttrErrorHandler) CopyDirOpt {
	return func(o *copyDirOpts) error {
		o.xeh = xeh
		return nil
	}
}

// WithAllowXAttrErrors allows ignoring xattr errors.
func WithAllowXAttrErrors() CopyDirOpt {
	xeh := func(dst, src, xattrKey string, err error) error {
		return nil
	}
	return WithXAttrErrorHandler(xeh)
}

// WithXAttrExclude allows for exclusion of specified xattr during CopyDir operation.
func WithXAttrExclude(keys ...string) CopyDirOpt {
	return func(o *copyDirOpts) error {
		if o.xex == nil {
			o.xex = make(map[string]struct{}, len(keys))
		}
		for _, key := range keys {
			o.xex[key] = struct{}{}
		}
		return nil
	}
}

// WithCopyFileSync ensures each file copied within CopyDir is fsynced to
// persistent storage before proceeding to the next file.
//
// By default, files are not synced. Versions prior to v0.5.0 never synced;
// v0.5.0 added unconditional per-file fsync which caused a performance
// regression.
func WithCopyFileSync() CopyDirOpt {
	return func(o *copyDirOpts) error {
		o.fileSync = true
		return nil
	}
}

// WithCopyDirSync ensures full crash durability during CopyDir.
// This implies file-level fsync (WithCopyFileSync) and additionally fsyncs
// each directory after all its entries have been copied.
//
// By default, neither files nor directories are synced. Versions prior to
// v0.5.0 never synced; v0.5.0 added unconditional per-file fsync which
// caused a performance regression.
func WithCopyDirSync() CopyDirOpt {
	return func(o *copyDirOpts) error {
		o.fileSync = true
		o.dirSync = true
		return nil
	}
}

// Reserved name suffixes used while publishing entries. See
// docs/crash-safe-copy.md for the crash-safety protocol.
const (
	copyTmpSuffix = ".cont-copy-tmp."
	copyBakSuffix = ".cont-copy-bak."
)

// copyJournal records every mutating action in arrival order so it can be
// replayed in reverse on failure or cancellation.
type copyJournal struct {
	actions    []journalAction
	rolledBack bool
}

type journalAction struct {
	// target is the final destination path.
	target string
	// created reports whether target did not exist before this copy and was
	// created by it. Created entries are removed on rollback.
	created bool
	// tmp is the reserved temporary path, empty once it has been published.
	tmp string
	// backup is the reserved path holding the pre-existing entry, empty when
	// target did not exist. On rollback it is renamed back to target; on
	// success it is removed.
	backup string
}

func (j *copyJournal) add(a journalAction) {
	j.actions = append(j.actions, a)
}

// rollback reverses every recorded action. Errors from individual steps are
// joined into the returned error and never stop the remaining rollback. It is
// idempotent: nested copyTree defers converge on a single replay.
func (j *copyJournal) rollback() error {
	if j.rolledBack {
		return nil
	}
	j.rolledBack = true
	var errs []error
	for i := len(j.actions) - 1; i >= 0; i-- {
		a := j.actions[i]

		if a.tmp != "" {
			// Publication never happened: drop the unpublished temporary
			// entry (temporary directories are removed recursively).
			if err := os.RemoveAll(a.tmp); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback: remove temp %s: %w", a.tmp, err))
			}
		}

		if a.backup == "" {
			// Entries this copy created have no pre-existing counterpart.
			// Remove published leaves directly; unpublished ones were
			// already dropped via their temp path above. Created directories
			// are emptied by those leaf removals and are then removed.
			if a.created && a.tmp == "" {
				if err := os.RemoveAll(a.target); err != nil && !os.IsNotExist(err) {
					errs = append(errs, fmt.Errorf("rollback: remove created %s: %w", a.target, err))
				}
			}
			continue
		}

		if a.created {
			// Defensive: a created entry must not carry a backup, but never
			// leave a reserved path behind.
			if err := os.RemoveAll(a.backup); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback: remove backup %s: %w", a.backup, err))
			}
			continue
		}

		if a.tmp == "" {
			// The new entry was published. Remove it and restore the
			// pre-existing entry from its backup.
			if err := os.RemoveAll(a.target); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback: remove published %s: %w", a.target, err))
				continue
			}
		}
		if err := os.Rename(a.backup, a.target); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("rollback: restore backup %s: %w", a.backup, err))
		}
	}
	return errors.Join(errs...)
}

// discardBackups removes every backup recorded for a successful copy. It is
// invoked only after the full tree has been published.
func (j *copyJournal) discardBackups() error {
	var errs []error
	for _, a := range j.actions {
		if a.backup == "" || a.created {
			continue
		}
		if err := os.RemoveAll(a.backup); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("cleanup backup %s: %w", a.backup, err))
		}
	}
	return errors.Join(errs...)
}

// backupsToSync returns the parent directories whose entries changed when
// backups were removed, for a final durability pass.
func (j *copyJournal) backupsToSync() []string {
	seen := map[string]struct{}{}
	var dirs []string
	for _, a := range j.actions {
		if a.backup == "" || a.created {
			continue
		}
		dir := filepath.Dir(a.backup)
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		dirs = append(dirs, dir)
	}
	return dirs
}

// CopyDir copies the directory from src to dst.
// Most efficient copy of files is attempted.
//
// On failure or context cancellation, entries created by this call are rolled
// back while pre-existing destination data is left untouched. See
// docs/crash-safe-copy.md for the persistence and recovery protocol.
func CopyDir(dst, src string, opts ...CopyDirOpt) error {
	return CopyDirContext(context.Background(), dst, src, opts...)
}

// CopyDirContext is CopyDir with cancellation. When ctx is cancelled, no
// further filesystem changes are made and the partial copy is rolled back.
func CopyDirContext(ctx context.Context, dst, src string, opts ...CopyDirOpt) error {
	var o copyDirOpts
	for _, opt := range opts {
		if err := opt(&o); err != nil {
			return err
		}
	}
	c := &copier{
		ctx:    ctx,
		opts:   &o,
		inodes: map[uint64]string{},
	}
	return c.copyTree(dst, src, true)
}

type copier struct {
	ctx    context.Context
	opts   *copyDirOpts
	j      copyJournal
	inodes map[uint64]string // source inode -> published destination path
	// failAt, when non-nil, is consulted before each entry is handled. It is
	// intended for tests that need to force a mid-copy failure.
	failAt func(target string) error
	// pendingDirMeta holds pre-existing directories whose metadata must be
	// applied only after the whole tree succeeds, so a failure or cancel
	// never leaves a caller-owned directory with partially mutated metadata.
	pendingDirMeta []dirMeta
}

type dirMeta struct {
	src string
	dst string
}

// copyTree copies src onto dst. root is true only for the top-level dst, whose
// parent directory must be synced when the copy itself created dst.
func (c *copier) copyTree(dst, src string, root bool) (retErr error) {
	if err := c.ctx.Err(); err != nil {
		return err
	}

	stat, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", src, err)
	}
	if !stat.IsDir() {
		return fmt.Errorf("source %s is not directory", src)
	}

	dstExisted := false
	if st, err := os.Lstat(dst); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("failed to lstat %s: %w", dst, err)
		}
		if err := c.makeDir(dst, stat.Mode()); err != nil {
			return err
		}
	} else {
		if !st.IsDir() {
			return fmt.Errorf("cannot copy to non-directory: %s", dst)
		}
		dstExisted = true
		// Metadata for a caller-owned directory is deferred until the full
		// tree succeeds; nothing about it is mutated during the copy.
		c.pendingDirMeta = append(c.pendingDirMeta, dirMeta{src: src, dst: dst})
	}

	// Any failure from here on, including cancellation, rolls back every
	// change recorded in the journal while leaving pre-existing data intact.
	defer func() {
		if retErr != nil {
			if rbErr := c.j.rollback(); rbErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("rollback failed: %w", rbErr))
			}
		}
	}()

	// Reclaim leftovers from a copy interrupted by a crash or SIGKILL.
	if err := sweepDir(dst); err != nil {
		return err
	}

	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	dr := &dirReader{f: f}

	for {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		entry := dr.Next()
		if entry == nil {
			break
		}
		source := filepath.Join(src, entry.Name())
		target := filepath.Join(dst, entry.Name())
		if c.failAt != nil {
			if err := c.failAt(target); err != nil {
				return err
			}
		}
		if err := c.handleEntry(target, source, entry); err != nil {
			return err
		}
	}
	if err := dr.Err(); err != nil {
		return err
	}

	// Post-order metadata: new directories take their final metadata now
	// (they are removed wholesale on rollback). Pre-existing directories are
	// applied once at the root after the entire tree is published.
	if !dstExisted {
		if err := copyFileInfo(stat, src, dst); err != nil {
			return fmt.Errorf("failed to copy file info for %s: %w", dst, err)
		}
		if err := copyXAttrs(dst, src, c.opts.xex, c.opts.xeh); err != nil {
			return fmt.Errorf("failed to copy xattrs: %w", err)
		}
	}

	if c.opts.dirSync {
		if err := syncDirectory(dst); err != nil {
			return err
		}
	}

	if !root {
		return nil
	}

	// Whole tree published: now apply metadata to the caller-owned
	// directories, in traversal order.
	for _, m := range c.pendingDirMeta {
		st, err := os.Stat(m.src)
		if err != nil {
			return fmt.Errorf("failed to stat %s: %w", m.src, err)
		}
		if err := copyFileInfo(st, m.src, m.dst); err != nil {
			return fmt.Errorf("failed to copy file info for %s: %w", m.dst, err)
		}
		if err := copyXAttrs(m.dst, m.src, c.opts.xex, c.opts.xeh); err != nil {
			return fmt.Errorf("failed to copy xattrs: %w", err)
		}
		if c.opts.dirSync {
			if err := syncDirectory(m.dst); err != nil {
				return err
			}
		}
	}

	// Top-level publication: remove pre-existing-entry backups, then persist
	// the affected parent directories.
	if err := c.j.discardBackups(); err != nil {
		return err
	}
	if c.opts.dirSync {
		for _, dir := range c.j.backupsToSync() {
			if err := syncDirectory(dir); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if !dstExisted {
			if err := syncDirectory(filepath.Dir(dst)); err != nil {
				return err
			}
		}
	}
	return nil
}

// makeDir creates a directory and records it for rollback.
func (c *copier) makeDir(target string, mode os.FileMode) error {
	if err := checkReserved(target); err != nil {
		return err
	}
	// Create with a permissive mode; the final mode is applied post-order.
	if err := os.Mkdir(target, mode.Perm()|0o700); err != nil {
		return fmt.Errorf("failed to mkdir %s: %w", target, err)
	}
	c.j.add(journalAction{target: target, created: true})
	return nil
}

func (c *copier) handleEntry(target, source string, entry os.DirEntry) error {
	fileInfo, err := entry.Info()
	if err != nil {
		return fmt.Errorf("failed to get file info for %s: %w", entry.Name(), err)
	}

	switch {
	case entry.IsDir():
		if _, err := os.Lstat(target); err != nil {
			if !os.IsNotExist(err) {
				return fmt.Errorf("failed to lstat %s: %w", target, err)
			}
			if err := c.makeDir(target, fileInfo.Mode()); err != nil {
				return err
			}
		} else if !fileInfo.IsDir() {
			return fmt.Errorf("cannot copy directory to non-directory: %s", target)
		}
		return c.copyTree(target, source, false)
	case (fileInfo.Mode() & os.ModeType) == 0:
		link, err := getLinkSource(target, fileInfo, c.inodes)
		if err != nil {
			return fmt.Errorf("failed to get hardlink: %w", err)
		}
		if link != "" {
			return c.publishHardlink(target, link, fileInfo)
		}
		return c.publishRegular(target, source, fileInfo)
	case (fileInfo.Mode() & os.ModeSymlink) == os.ModeSymlink:
		return c.publishSymlink(target, source, fileInfo)
	case (fileInfo.Mode() & os.ModeDevice) == os.ModeDevice,
		(fileInfo.Mode() & os.ModeNamedPipe) == os.ModeNamedPipe,
		(fileInfo.Mode() & os.ModeSocket) == os.ModeSocket:
		return c.publishIrregular(target, fileInfo)
	default:
		log.L.Warnf("unsupported mode: %s: %s", source, fileInfo.Mode())
		return nil
	}
}

// reserveTarget prepares target for atomic publication. It returns the
// temporary path, the journal action's index and the action itself. When
// target exists, the pre-existing entry is moved aside to a backup path and
// is restored on rollback or discarded only after a successful full-tree copy.
func (c *copier) reserveTarget(target string) (string, int, journalAction, error) {
	if err := checkReserved(target); err != nil {
		return "", -1, journalAction{}, err
	}
	action := journalAction{target: target}
	tmp, err := mktempName(target, copyTmpSuffix)
	if err != nil {
		return "", -1, action, err
	}
	action.tmp = tmp

	if _, err := os.Lstat(target); err == nil {
		backup, err := mktempName(target, copyBakSuffix)
		if err != nil {
			return "", -1, action, err
		}
		if err := os.Rename(target, backup); err != nil {
			return "", -1, action, fmt.Errorf("failed to back up %s: %w", target, err)
		}
		action.backup = backup
	} else if !os.IsNotExist(err) {
		return "", -1, action, fmt.Errorf("failed to lstat %s: %w", target, err)
	} else {
		action.created = true
	}

	idx := len(c.j.actions)
	c.j.add(action)
	return tmp, idx, action, nil
}

// commit publishes tmp onto the action's target and, in durable mode, syncs
// the parent directory so the directory-entry change reaches storage.
func (c *copier) commit(idx int, action journalAction) error {
	if err := os.Rename(action.tmp, action.target); err != nil {
		return fmt.Errorf("failed to publish %s: %w", action.target, err)
	}
	action.tmp = ""
	// Record the published state at the same journal slot.
	c.j.actions[idx] = action

	if c.opts.dirSync {
		if err := syncDirectory(filepath.Dir(action.target)); err != nil {
			return err
		}
	}
	return nil
}

func (c *copier) publishRegular(target, source string, fi os.FileInfo) error {
	tmp, idx, action, err := c.reserveTarget(target)
	if err != nil {
		return err
	}
	if err := copyFile(tmp, source, c.opts.fileSync); err != nil {
		return fmt.Errorf("failed to copy file: %w", err)
	}
	// Metadata is applied and synced on the temporary inode before the
	// directory entry is published.
	if err := copyFileInfo(fi, source, tmp); err != nil {
		return fmt.Errorf("failed to copy file info: %w", err)
	}
	if err := copyXAttrs(tmp, source, c.opts.xex, c.opts.xeh); err != nil {
		return fmt.Errorf("failed to copy xattrs: %w", err)
	}
	if c.opts.fileSync {
		if err := syncPath(tmp); err != nil {
			return fmt.Errorf("failed to sync target %s: %w", tmp, err)
		}
	}
	return c.commit(idx, action)
}

func (c *copier) publishHardlink(target, linkSource string, fi os.FileInfo) error {
	tmp, idx, action, err := c.reserveTarget(target)
	if err != nil {
		return err
	}
	// Build the link at the temporary name, then publish atomically. The
	// temporary directory entry is dropped on rollback without affecting the
	// already-published source inode.
	if err := os.Link(linkSource, tmp); err != nil {
		return fmt.Errorf("failed to create hard link: %w", err)
	}
	// chmod/xattrs are shared inode state and were already set when the
	// inode was first copied; only entry-scoped metadata is reapplied.
	if err := copyLinkInfo(fi, tmp); err != nil {
		return fmt.Errorf("failed to copy link info: %w", err)
	}
	if c.opts.fileSync {
		if err := syncPath(tmp); err != nil {
			return fmt.Errorf("failed to sync target %s: %w", tmp, err)
		}
	}
	return c.commit(idx, action)
}

func (c *copier) publishSymlink(target, source string, fi os.FileInfo) error {
	link, err := os.Readlink(source)
	if err != nil {
		return fmt.Errorf("failed to read link: %s: %w", source, err)
	}
	tmp, idx, action, err := c.reserveTarget(target)
	if err != nil {
		return err
	}
	if err := os.Symlink(link, tmp); err != nil {
		return fmt.Errorf("failed to create symlink: %s: %w", tmp, err)
	}
	if err := copyFileInfo(fi, source, tmp); err != nil {
		return fmt.Errorf("failed to copy file info: %w", err)
	}
	if err := copyXAttrs(tmp, source, c.opts.xex, c.opts.xeh); err != nil {
		return fmt.Errorf("failed to copy xattrs: %w", err)
	}
	return c.commit(idx, action)
}

func (c *copier) publishIrregular(target string, fi os.FileInfo) error {
	tmp, idx, action, err := c.reserveTarget(target)
	if err != nil {
		return err
	}
	if err := copyIrregular(tmp, fi); err != nil {
		return fmt.Errorf("failed to create irregular file: %w", err)
	}
	if err := copyFileInfo(fi, action.target, tmp); err != nil {
		return fmt.Errorf("failed to copy file info: %w", err)
	}
	if c.opts.fileSync {
		if err := syncPath(tmp); err != nil {
			return fmt.Errorf("failed to sync target %s: %w", tmp, err)
		}
	}
	return c.commit(idx, action)
}

// mktempName returns a currently non-existent reserved path alongside target.
func mktempName(target, suffix string) (string, error) {
	for range 100 {
		name := target + suffix + randomSuffix()
		if _, err := os.Lstat(name); err != nil {
			if os.IsNotExist(err) {
				return name, nil
			}
			return "", err
		}
	}
	return "", fmt.Errorf("could not allocate temporary name for %s", target)
}

// checkReserved rejects destination paths that collide with a reserved suffix,
// so user data can never be mistaken for copy working state.
func checkReserved(path string) error {
	base := filepath.Base(path)
	if strings.Contains(base, copyTmpSuffix) || strings.Contains(base, copyBakSuffix) {
		return fmt.Errorf("refusing to copy onto reserved path %s", path)
	}
	return nil
}

// sweepDir reconciles reserved entries left by an interrupted copy:
// unpublished temporaries are removed; backups are restored when the final
// entry is missing, otherwise discarded.
func sweepDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("failed to sweep %s: %w", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		var finalName, suffix string
		switch {
		case strings.Contains(name, copyBakSuffix):
			suffix = copyBakSuffix
		case strings.Contains(name, copyTmpSuffix):
			suffix = copyTmpSuffix
		default:
			continue
		}
		// Cut at the first reserved marker so a final name that itself
		// contains a marker is reconstructed correctly. Bak is checked first
		// because a backup may embed a temporary name.
		finalName, _, _ = strings.Cut(name, suffix)
		finalPath := filepath.Join(dir, finalName)
		reserved := filepath.Join(dir, name)

		if suffix == copyTmpSuffix {
			if err := os.RemoveAll(reserved); err != nil {
				return fmt.Errorf("sweep: remove stale temp %s: %w", reserved, err)
			}
			continue
		}
		if _, err := os.Lstat(finalPath); err != nil {
			if !os.IsNotExist(err) {
				return err
			}
			// Publication did not complete: hand the old entry back.
			if err := os.Rename(reserved, finalPath); err != nil {
				return fmt.Errorf("sweep: restore %s: %w", reserved, err)
			}
		} else {
			// New entry is in place; the backup is leftover cleanup work.
			if err := os.RemoveAll(reserved); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("sweep: remove stale backup %s: %w", reserved, err)
			}
		}
	}
	return nil
}

type CopyFileOpt func(*copyFileConfig)

type copyFileConfig struct {
	sync bool
}

// WithFileSync ensures the copied file is fsynced to persistent
// storage before returning.
//
// By default, files are not synced. Versions prior to v0.5.0 never synced;
// v0.5.0 added unconditional per-file fsync which caused a performance regression.
func WithFileSync() CopyFileOpt {
	return func(c *copyFileConfig) {
		c.sync = true
	}
}

// CopyFile copies the source file to the target.
// The most efficient means of copying is used for the platform.
func CopyFile(target, source string, opts ...CopyFileOpt) error {
	var cfg copyFileConfig
	for _, o := range opts {
		o(&cfg)
	}
	return copyFile(target, source, cfg.sync)
}

func openAndCopyFile(target, source string, sync bool) error {
	src, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("failed to open source %s: %w", source, err)
	}
	defer src.Close()
	tgt, err := os.Create(target)
	if err != nil {
		return fmt.Errorf("failed to open target %s: %w", target, err)
	}
	defer tgt.Close()

	if _, err = copyFileContent(tgt, src); err != nil {
		return err
	}
	if sync {
		if err := tgt.Sync(); err != nil {
			return fmt.Errorf("failed to sync target %s: %w", target, err)
		}
	}
	return nil
}
