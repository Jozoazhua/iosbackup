package backupstore

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Only the 256 payload buckets are eligible. Always rebuild the top-level
// metadata (including Info.plist, which the tool may rewrite before unlock).
func payloadBucket(path string) bool {
	name, _, _ := strings.Cut(path, "/")
	return len(name) == 2 && strings.Trim(name, "0123456789abcdef") == ""
}

type payloadStamp struct {
	treeStamp
	allocated int64
}

func (p *payloadStamp) add(path string, info os.FileInfo) {
	if !payloadBucket(path) || (!info.IsDir() && len(path) == 2) {
		return
	}
	var id string
	if info.IsDir() {
		// Moving a bucket into the next transaction changes its ctime.
		id = fmt.Sprint(info.Sys().(*syscall.Stat_t).Ino)
		p.Directories++
	} else {
		id = fileIdentity(info)
		p.Files++
		p.Bytes += info.Size()
		p.allocated += allocatedBytes(info)
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%d\x00%s", path, info.Size(), info.Mode(), info.ModTime().UnixNano(), id)))
	for i := range h {
		p.Digest[i] ^= h[i]
	}
}

// RetryCopy is held only in memory, never reconstructed from failed work.
type RetryCopy struct {
	store   *Store
	work    Work
	source  string
	before  treeStamp
	payload payloadStamp
}

func (s *Store) RetryCopy(work Work, report CopyReport) *RetryCopy {
	if report.Phase != "completed" || report.proof == nil || report.proof.payload.Bytes == 0 {
		return nil
	}
	proof := *report.proof
	proof.store, proof.work = s, work
	return &proof
}

func (r *RetryCopy) Matches(s *Store, id string) bool {
	return r != nil && r.store == s && r.work.ID == id
}
func (r *RetryCopy) Discard() error { return r.store.AbortWork(context.Background(), r.work.ID) }

// Both directories are unpublished transactions. A crash during the moves
// leaves only reclaimable work. Never link a file to a published object.
func (r *RetryCopy) transfer(ctx context.Context, source string, dst *os.Root, before treeStamp) (payloadStamp, error) {
	var zero payloadStamp
	if r.source != source || r.before != before {
		return zero, nil
	}
	s := r.store
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkReady(); err != nil {
		return zero, err
	}
	target := filepath.Base(filepath.Dir(dst.Name()))
	for _, id := range []string{r.work.ID, target} {
		tx, err := s.readTransaction(id)
		if err != nil {
			return zero, err
		}
		if tx.Phase != "work" {
			return zero, ErrConflict
		}
		lock, err := s.lockWork(id, syscall.LOCK_EX)
		if err != nil {
			return zero, err
		}
		defer lock.Close()
	}
	from := filepath.Join("work", r.work.ID, s.identity.UDID)
	to := filepath.Join("work", target, s.identity.UDID)
	actual, err := dst.Stat(".")
	if err != nil {
		return zero, err
	}
	expected, err := s.root.Lstat(to)
	if err != nil || !os.SameFile(actual, expected) || from == to {
		return zero, ErrInvalid
	}
	if err := s.checkObjectShape(filepath.Dir(from)); err != nil {
		return zero, err
	}
	root, err := s.root.OpenRoot(from)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	s.mu.Unlock()
	defer s.mu.Lock()
	var got payloadStamp
	var buckets []string
	err = walkTree(ctx, root, func(path string, info os.FileInfo) error {
		if !info.IsDir() && info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return ErrUnsafe
		}
		if len(path) == 2 && info.IsDir() && payloadBucket(path) {
			buckets = append(buckets, path)
		}
		got.add(path, info)
		return nil
	})
	if err != nil {
		return zero, err
	}
	if got.treeStamp != r.payload.treeStamp {
		return zero, nil
	}
	for _, name := range buckets {
		if err = ctx.Err(); err != nil {
			return zero, err
		}
		if err = s.root.Rename(filepath.Join(from, name), filepath.Join(to, name)); err != nil {
			return zero, err
		}
	}
	return got, nil
}
