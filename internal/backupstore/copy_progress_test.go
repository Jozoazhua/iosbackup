package backupstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyFileDataProgressAndIsolation(t *testing.T) {
	for _, size := range []int{0, 128 << 10, 128<<10 + 1, 5<<20 + 13} {
		src, dst := copyFixture(t)
		data := bytes.Repeat([]byte("backup123"), size/9+1)[:size]
		if err := os.WriteFile(filepath.Join(src, "large"), data, 0600); err != nil {
			t.Fatal(err)
		}
		report, err := CopyTree(t.Context(), src, dst, CopyOptions{})
		if err != nil || report.Bytes != report.TotalBytes || report.Mode != "copy" || report.ClonedBytes != 0 {
			t.Fatalf("size %d: %+v %v", size, report, err)
		}
		got, err := os.ReadFile(filepath.Join(dst, "large"))
		if err != nil || !bytes.Equal(data, got) {
			t.Fatalf("incorrect copy of %d bytes: %v", size, err)
		}
		if err := os.Truncate(filepath.Join(dst, "large"), 0); err != nil {
			t.Fatal(err)
		}
		original, err := os.ReadFile(filepath.Join(src, "large"))
		if err != nil || !bytes.Equal(original, data) {
			t.Fatalf("modified original of %d bytes: %v", size, err)
		}
	}
}

func TestCopyFileDataCancelWithinFile(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "copy")
	const size = 20 << 20
	if err := os.WriteFile(filepath.Join(src, "large"), make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var at int64
	report, err := CopyTree(ctx, src, dst, CopyOptions{Progress: func(r CopyReport) {
		if r.Phase == "copying" && r.Bytes > 0 && at == 0 {
			at = r.Bytes
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || at == 0 || at >= size || report.Bytes != at || report.Files != 0 {
		t.Fatalf("cancelled at %d: %+v %v", at, report, err)
	}
}

func TestCopyProgressReportsTotalsAndLargeFileActivity(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "copy")
	f, err := os.Create(filepath.Join(src, "large"))
	if err != nil {
		t.Fatal(err)
	}
	const size = 64 << 20
	if err = f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	var reports []CopyReport
	_, err = CopyTree(context.Background(), src, dst, CopyOptions{Progress: func(r CopyReport) { reports = append(reports, r) }})
	if err != nil {
		t.Fatal(err)
	}
	partial := false
	for _, r := range reports {
		if r.Bytes > 0 && r.Bytes < size {
			partial = true
		}
	}
	if !partial {
		t.Fatal("large file has no progress until completed")
	}
	if len(reports) > 20 {
		t.Fatal("progress not throttled", len(reports))
	}
	var last map[string]any
	b, _ := json.Marshal(reports[len(reports)-1])
	json.Unmarshal(b, &last)
	if last["Phase"] != "completed" || last["TotalBytes"] != float64(size) || last["TotalsKnown"] != true {
		t.Fatal("missing final phase or totals", last)
	}
}

func TestCopyProgressCancellationHasTerminalReport(t *testing.T) {
	src, dst := copyFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var last CopyReport
	_, err := CopyTree(ctx, src, dst, CopyOptions{Progress: func(r CopyReport) {
		last = r
		if r.Files > 0 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var payload map[string]any
	b, _ := json.Marshal(last)
	json.Unmarshal(b, &payload)
	if payload["Phase"] != "cancelled" {
		t.Fatal("missing cancelled progress", payload)
	}
}
