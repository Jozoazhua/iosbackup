package app

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"iosbackup/internal/backupstore"
	"iosbackup/internal/boundedio"
	"iosbackup/internal/i18n"
)

type diffRequest struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Verify bool   `json:"verify"`
}
type diffCounts struct {
	Added     int   `json:"added"`
	Removed   int   `json:"removed"`
	Changed   int   `json:"changed"`
	Unknown   int   `json:"unknown"`
	Unchanged int   `json:"unchanged"`
	Before    int64 `json:"before"`
	After     int64 `json:"after"`
	Partial   bool  `json:"partial,omitempty"`
}
type diffFile struct {
	Domain string `json:"domain"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Before int64  `json:"before"`
	After  int64  `json:"after"`
}
type backupDiff struct {
	diffCounts
	Categories map[string]*diffCounts `json:"categories"`
	Apps       map[string]*diffCounts `json:"apps"`
	Files      []diffFile             `json:"files"`
	Truncated  bool                   `json:"truncated"`
}
type diffEntry struct {
	backupIndexRecord
	size int64
	root *os.Root
}

func (e diffEntry) compare(other diffEntry) int {
	if c := strings.Compare(e.Domain, other.Domain); c != 0 {
		return c
	}
	return strings.Compare(e.RelativePath, other.RelativePath)
}

// Only explicitly requested for plaintext objects of matching size. fileID identifies a path.
func (e diffEntry) digest(ctx context.Context) (string, error) {
	id := strings.ToLower(e.FileID)
	if !backupFileIDPattern.MatchString(id) {
		return "", errBackupIndexUnsafeSource
	}
	f, info, err := openBackupIndexRegular(e.root, id[:2]+"/"+id)
	if errors.Is(err, os.ErrNotExist) {
		f, info, err = openBackupIndexRegular(e.root, id)
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info.Size() != e.size {
		return "", backupstore.ErrConflict
	}
	return boundedio.FileSHA256(ctx, f, e.size)
}

// Each iterator holds just one row. Stopping either side unwinds its sqlite process and temporary manifest.
func (m *backupIndexCoordinator) diffRows(ctx context.Context, src backupIndexSource, root *os.Root, encrypted bool) iter.Seq2[diffEntry, error] {
	return func(yield func(diffEntry, error) bool) {
		var prev diffEntry
		seen, stopped := false, false
		emit := func(r backupIndexRecord, size int64) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			e := diffEntry{r, size, root}
			if seen && prev.compare(e) >= 0 {
				return errBackupIndexUnavailable
			}
			seen, prev = true, e
			if !yield(e, nil) {
				stopped = true
				return context.Canceled
			}
			return nil
		}
		var err error
		if encrypted {
			err = m.visitEncryptedBackup(ctx, src, emit)
		} else {
			_, err = streamLocalBackupIndex(ctx, src, nil, m.app.manifestRows, func(r backupIndexRecord) error {
				if r.Flags != 1 {
					return nil
				}
				n, err := src.backupObjectSize(root, r.FileID)
				if err != nil {
					return err
				}
				return emit(r, n)
			})
		}
		if err != nil && !stopped {
			yield(diffEntry{}, err)
		}
	}
}

func (c *diffCounts) add(f diffFile) {
	switch f.Kind {
	case "added":
		c.Added++
	case "removed":
		c.Removed++
	case "changed":
		c.Changed++
	case "unknown":
		c.Unknown++
	case "unchanged":
		c.Unchanged++
	}
	c.Before += max(0, f.Before)
	c.After += max(0, f.After)
	c.Partial = c.Partial || f.Before < 0 || f.After < 0
}

func (d *backupDiff) record(e diffEntry, kind string, before, after int64) error {
	if _, err := checkedBackupIndexSize(d.Before, max(0, before)); err != nil {
		return err
	}
	if _, err := checkedBackupIndexSize(d.After, max(0, after)); err != nil {
		return err
	}
	f := diffFile{e.Domain, e.RelativePath, kind, before, after}
	d.add(f)
	app := isBackupAppDomain(e.Domain)
	category := backupCategory(e.Domain, e.RelativePath, app)
	if d.Categories[category] == nil {
		d.Categories[category] = &diffCounts{}
	}
	d.Categories[category].add(f)
	if app {
		if len(e.Domain) > 300 || (len(d.Apps) >= 4096 && d.Apps[e.Domain] == nil) {
			d.Truncated = true
		} else {
			if d.Apps[e.Domain] == nil {
				d.Apps[e.Domain] = &diffCounts{}
			}
			d.Apps[e.Domain].add(f)
		}
	}
	// Bound path disclosure and memory, while counting the entire manifest.
	if kind == "unchanged" {
		return nil
	}
	const limit = 200
	weight := func(f diffFile) int64 {
		if f.Kind == "unknown" {
			return -1
		}
		return max(f.Before, f.After)
	}
	i := sort.Search(len(d.Files), func(i int) bool { return weight(d.Files[i]) < weight(f) })

	if len(d.Files) == limit {
		d.Truncated = true
	}
	if i < limit {
		f.Domain, f.Path = analysisLabel(f.Domain, 300), analysisLabel(f.Path, 1024)
		d.Files = slices.Insert(d.Files, i, f)[:min(len(d.Files)+1, limit)]
	}
	return nil
}

func mergeBackupDiff(ctx context.Context, left, right iter.Seq2[diffEntry, error], verify bool) (*backupDiff, error) {
	nextA, stopA := iter.Pull2(left)
	defer stopA()
	nextB, stopB := iter.Pull2(right)
	defer stopB()
	d := &backupDiff{Categories: map[string]*diffCounts{}, Apps: map[string]*diffCounts{}}
	a, ea, okA := nextA()
	b, eb, okB := nextB()
	for okA || okB {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if ea != nil {
			return nil, ea
		}
		if eb != nil {
			return nil, eb
		}
		switch {
		case !okB || okA && a.compare(b) < 0:
			if err := d.record(a, "removed", a.size, 0); err != nil {
				return nil, err
			}
			a, ea, okA = nextA()
		case !okA || a.compare(b) > 0:
			if err := d.record(b, "added", 0, b.size); err != nil {
				return nil, err
			}
			b, eb, okB = nextB()
		default:
			kind := "unknown"
			if a.size >= 0 && b.size >= 0 {
				if a.size != b.size {
					kind = "changed"
				} else if verify {
					x, err := a.digest(ctx)
					if err != nil {
						return nil, err
					}
					y, err := b.digest(ctx)
					if err != nil {
						return nil, err
					}
					kind = "unchanged"
					if x != y {
						kind = "changed"
					}
				}
			}
			if err := d.record(b, kind, a.size, b.size); err != nil {
				return nil, err
			}
			a, ea, okA = nextA()
			b, eb, okB = nextB()
		}
	}
	return d, ctx.Err()
}

type diffRun struct {
	background bool
	cancel     context.CancelFunc
	done       chan struct{}
}
type diffCache struct {
	sources [2]string
	result  *backupDiff
}

func (m *backupIndexCoordinator) cancelDiffUnsafe(udid string) <-chan struct{} {
	delete(m.diffCache, udid)
	if run := m.diffs[udid]; run != nil {
		run.cancel()
		return run.done
	}
	return nil
}

// Wait for the ordinary index refresh before spending the shared reader slot.
func (m *backupIndexCoordinator) prefetchDiff(udid string, epoch uint64, q diffRequest) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.epochs[udid] != epoch {
		return
	}
	index := m.jobs[udid]
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		if index != nil {
			<-index.done
		}
		// Optional analysis never changes the outcome of a published backup.
		_, _ = m.compareHistory(m.rootContext(), udid, q, &epoch)
	}()
}

func (m *backupIndexCoordinator) compareHistory(parent context.Context, udid string, q diffRequest, epoch *uint64) (*backupDiff, error) {
	m.mu.Lock()
	if running := m.diffs[udid]; running != nil && running.background && epoch == nil {
		m.mu.Unlock()
		select {
		case <-parent.Done():
			return nil, parent.Err()
		case <-running.done:
		}
		m.mu.Lock()
	}
	if epoch != nil && *epoch != m.epochs[udid] {
		m.mu.Unlock()
		return nil, context.Canceled
	}
	m.app.mu.RLock()
	busy := m.app.backupInProgress[udid] || m.app.isDeviceRemovedUnsafe(udid)
	m.app.mu.RUnlock()
	if m.closed || busy || m.writes[udid] != nil || m.diffs[udid] != nil {
		m.mu.Unlock()
		return nil, backupstore.ErrBusy
	}
	ctx, cancel := context.WithTimeout(parent, time.Hour)
	if m.diffs == nil {
		m.diffs = map[string]*diffRun{}
		m.diffCache = map[string]diffCache{}
	}
	run := &diffRun{cancel: cancel, done: make(chan struct{}), background: epoch != nil}
	m.diffs[udid] = run
	m.workers.Add(1)
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.diffs, udid)
		close(run.done)
		m.mu.Unlock()
		m.workers.Done()
	}()
	select {
	case m.slot <- struct{}{}:
		defer func() { <-m.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var points [2]backupstore.Point
	var sources [2]backupIndexSource
	var roots [2]*os.Root
	var keys [2]string
	for i, id := range []string{q.From, q.To} {
		s, _, p, err := m.app.findHistoryPoint(id, udid)
		if err != nil {
			return nil, err
		}
		if p.UDID != udid || p.State != "normal" || p.Generation.Kind == "unknown" || (q.Verify && p.Generation.Kind != "unencrypted") {
			return nil, backupstore.ErrConflict
		}
		if i == 1 && (id == q.From || !sameBackupGeneration(points[0].Generation, p.Generation)) {
			return nil, backupstore.ErrConflict
		}
		lease, err := s.Acquire(id)
		if err != nil {
			return nil, err
		}
		defer lease.Close()
		src, err := resolveBackupIndexSourceAt(ctx, udid, filepath.Dir(lease.Directory))
		if err != nil {
			return nil, err
		}
		if src.Directory != lease.Directory {
			return nil, errBackupIndexUnsafeSource
		}
		points[i], sources[i], roots[i] = p, src, lease.Root
		keys[i] = id + ":" + src.Identity + ":" + src.Fingerprint
	}
	m.mu.Lock()
	cache := m.diffCache[udid]
	m.mu.Unlock()
	encrypted := points[0].Generation.Kind == "encrypted"
	if !q.Verify && cache.sources == keys && cache.result != nil {
		// Both points share a credential reference. Don't expose cached paths after removal.
		if encrypted {
			env, err := m.app.historyGenerationPasswordEnv(udid, points[0].Generation)
			if err != nil {
				return nil, err
			}
			if len(env) == 0 {
				return nil, indexReadError(i18n.BackupPasswordMissing, errBackupIndexEncrypted, nil)
			}
		}
		return cache.result, ctx.Err()
	}
	result, err := mergeBackupDiff(ctx, m.diffRows(ctx, sources[0], roots[0], encrypted), m.diffRows(ctx, sources[1], roots[1], encrypted), q.Verify)
	if err != nil {
		return nil, err
	}
	for _, src := range sources {
		fp, err := backupIndexSourceFingerprint(ctx, src)
		if err != nil {
			return nil, err
		}
		if fp != src.Fingerprint {
			return nil, backupstore.ErrConflict
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !q.Verify {
		if len(m.diffCache) >= 4 {
			clear(m.diffCache)
		}
		m.diffCache[udid] = diffCache{keys, result}
	}
	return result, nil
}

func (app *application) handleBackupDiff(w http.ResponseWriter, r *http.Request, udid string) {
	if r.Method != http.MethodPost {
		writeError(w, 405, i18n.MethodNotAllowed)
		return
	}
	var q diffRequest
	if !historyBody(w, r, &q) {
		return
	}
	if !backupstore.ValidID(q.From) || !backupstore.ValidID(q.To) || q.From == q.To {
		historyError(w, backupstore.ErrInvalid)
		return
	}
	result, err := app.backupIndexManager().compareHistory(r.Context(), udid, q, nil)
	if err != nil {
		if errors.Is(err, backupstore.ErrBusy) || errors.Is(err, backupstore.ErrConflict) || errors.Is(err, os.ErrNotExist) {
			historyError(w, err)
		} else {
			writeError(w, 409, backupIndexErrorCode(err))
		}
		return
	}
	writeJSON(w, 200, result)
}
