package backupstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func smallFiles(t testing.TB, count int) string {
	t.Helper()
	dir := t.TempDir()
	for i := 0; i < count; i++ {
		name := filepath.Join(dir, fmt.Sprintf("%02x/%040x", i/289, i))
		if i%289 == 0 {
			if err := os.Mkdir(filepath.Dir(name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(name, bytes.Repeat([]byte{byte(i)}, 4096), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func BenchmarkCopySmallFiles(b *testing.B) {
	src := smallFiles(b, 2048)
	parent := b.TempDir()
	b.SetBytes(2048 * 4096)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst := filepath.Join(parent, fmt.Sprint(i))
		if _, err := CopyTree(b.Context(), src, dst, CopyOptions{TrackRetry: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestExpiredRetryCannotDiscardSealingWork(t *testing.T) {
	s := storeFixture(t)
	w, p := preparePoint(t, s)
	retry := &RetryCopy{store: s, work: w}
	if err := s.StageSealing(w.ID, p); err != nil {
		t.Fatal(err)
	}
	if err := retry.Discard(); !errors.Is(err, ErrConflict) {
		t.Fatalf("discard during sealing returned %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Directory, "Info.plist")); err != nil || string(data) != "original" {
		t.Fatalf("sealing work changed after retry expired: %q, %v", data, err)
	}
}

func TestCopyBatchIsolationAndProgress(t *testing.T) {
	src := smallFiles(t, 350)
	dst := filepath.Join(t.TempDir(), "out")
	when := time.Unix(1600000000, 0)
	if err := os.Chtimes(filepath.Join(src, "00"), when, when); err != nil {
		t.Fatal(err)
	}
	var prev CopyReport
	report, err := CopyTree(t.Context(), src, dst, CopyOptions{TrackRetry: true, Progress: func(r CopyReport) {
		if r.Files < prev.Files || r.Bytes < prev.Bytes {
			t.Error("progress went backwards")
		}
		prev = r
	}})
	if err != nil || report.Files != 350 || report.Bytes != 350*4096 || prev.Phase != "completed" {
		t.Fatal(report, err)
	}
	if st, err := os.Stat(filepath.Join(dst, "00")); err != nil || !st.ModTime().Equal(when) {
		t.Fatal("directory not restored after writes", err)
	}
	for i := 0; i < 350; i++ {
		name := fmt.Sprintf("%02x/%040x", i/289, i)
		v, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil || !bytes.Equal(v, bytes.Repeat([]byte{byte(i)}, 4096)) {
			t.Fatal(name, err)
		}
	}
}

func TestCopyBatchCancel(t *testing.T) {
	src := smallFiles(t, 48)
	for i := 0; i < 48; i++ {
		if err := os.Truncate(filepath.Join(src, fmt.Sprintf("00/%040x", i)), 512<<10); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(t.TempDir(), "out")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	report, err := CopyTree(ctx, src, dst, CopyOptions{Progress: func(r CopyReport) {
		if r.Phase == "copying" && r.Bytes > 0 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || report.Phase != "cancelled" || report.Bytes <= 0 || report.Bytes >= report.TotalBytes {
		t.Fatal(report, err)
	}
}

func TestCopyRetryRespectsWriterAndCapacity(t *testing.T) {
	s := storeFixture(t)
	src := smallFiles(t, 64)
	w, err := s.NewWork("first")
	if err != nil {
		t.Fatal(err)
	}
	report, err := CopyTree(t.Context(), src, w.Directory, CopyOptions{TrackRetry: true})
	if err != nil {
		t.Fatal(err)
	}
	retry := s.RetryCopy(w, report)
	if retry == nil {
		t.Fatal("missing retry")
	}
	lock, err := s.HoldWorkWriter(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	run := func() (CopyReport, error) {
		target, err := s.NewWork("retry")
		if err != nil {
			t.Fatal(err)
		}
		return copyTreeWith(t.Context(), src, target.Directory, CopyOptions{Retry: retry, ReserveBytes: 1}, func(string) (Capacity, error) {
			// Only the root directory and reserve fit, not a second copy.
			return Capacity{BytesKnown: true, Bytes: 1, InodesKnown: true, Inodes: 33}, nil
		}, cloneFile)
	}
	if _, err := run(); !errors.Is(err, ErrBusy) {
		t.Fatal("writer did not prevent reuse", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := run()
	if err != nil || got.ReusedBytes != report.TotalBytes || got.Files != report.Files {
		t.Fatal(got, err)
	}
}
