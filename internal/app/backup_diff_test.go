package app

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiffMergeAndExplicitVerification(t *testing.T) {
	sequence := func(rows ...diffEntry) iter.Seq2[diffEntry, error] {
		return func(yield func(diffEntry, error) bool) {
			for _, r := range rows {
				if !yield(r, nil) {
					return
				}
			}
		}
	}
	entry := func(path string, n int64) diffEntry {
		return diffEntry{backupIndexRecord: backupIndexRecord{Domain: "AppDomain-myapp", RelativePath: path}, size: n}
	}
	d, err := mergeBackupDiff(t.Context(), sequence(entry("a", 2), entry("b", 7), entry("c", 4)), sequence(entry("b", 7), entry("c", 9), entry("d", -1)), false)
	if err != nil || d.Added != 1 || d.Removed != 1 || d.Changed != 1 || d.Unknown != 1 || d.Before != 13 || d.After != 16 || !d.Partial || d.Apps["AppDomain-myapp"].Changed != 1 || len(d.Files) != 4 {
		t.Fatalf("%+v %v", d, err)
	}
	file := func(data string) diffEntry {
		e := entry("a", int64(len(data)))
		e.FileID = strings.Repeat("a", 40)
		path := t.TempDir()
		if err := os.WriteFile(filepath.Join(path, e.FileID), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { root.Close() })
		e.root = root
		return e
	}
	a, b := file("aaa"), file("bbb")
	d, err = mergeBackupDiff(t.Context(), sequence(a), sequence(b), true)
	if err != nil || d.Changed != 1 {
		t.Fatal(d, err)
	}
	d, err = mergeBackupDiff(t.Context(), sequence(a), sequence(a), true)
	if err != nil || d.Unchanged != 1 {
		t.Fatal(d, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = mergeBackupDiff(ctx, sequence(a), sequence(b), true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDiffHistoryRoute(t *testing.T) {
	a := historyTestApp(t)
	a.manifestRows = func(ctx context.Context, path string, emit func(backupManifestRow) error) error {
		name, err := os.ReadFile(filepath.Join(filepath.Dir(path), "payload"))
		if err != nil {
			return err
		}
		return emit(backupManifestRow{Domain: "MediaDomain", RelativePath: string(name), Flags: 1, FileID: strings.Repeat("1", 40)})
	}
	if err := a.initializeSecurity(); err != nil {
		t.Fatal(err)
	}
	h := a.setupRoutes()
	q := diffRequest{}
	for _, name := range []string{"a.jpg", "b.jpg"} {
		historyCommand(t, a, "finished", name, 0, nil)
		if err := a.PerformBackup("CONTROL"); err != nil {
			t.Fatal(err)
		}
		st, err := a.backupStorage.deviceState("CONTROL")
		if err != nil {
			t.Fatal(err)
		}
		q.From, q.To = q.To, st.LatestPoint
	}
	const base = "/api/backup-history/CONTROL/diff"
	w := historyRequest(t, a, h, "POST", base, q)
	var d backupDiff
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Added != 1 || d.Removed != 1 || !d.Partial || strings.Contains(w.Body.String(), a.paths.BackupsRoot) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w = historyRequest(t, a, h, "POST", "/api/backup-history/OTHER/diff", q); w.Code != 404 {
		t.Fatal(w.Code)
	}
	q.From = q.To
	if w = historyRequest(t, a, h, "POST", base, q); w.Code != 400 {
		t.Fatal(w.Code)
	}
}

func TestBackupPreemptsDiff(t *testing.T) {
	a := historyTestApp(t)
	historyCommand(t, a, "finished", "data", 0, nil)
	m := a.backupIndexManager()
	q := diffRequest{}
	for i := 0; i < 2; i++ {
		if err := a.PerformBackup("CONTROL"); err != nil {
			t.Fatal(err)
		}
		st, _ := a.backupStorage.deviceState("CONTROL")
		q.From, q.To = q.To, st.LatestPoint
	}
	m.workers.Wait()
	q.Verify = true
	entered := make(chan struct{}, 1)
	a.manifestRows = func(ctx context.Context, path string, emit func(backupManifestRow) error) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() { _, err := m.compareHistory(t.Context(), "CONTROL", q, nil); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("reader not started")
	}
	a.beginBackupIndexWrite("CONTROL", "", false)
	defer a.finishBackupIndexWrite("CONTROL", false, false)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
