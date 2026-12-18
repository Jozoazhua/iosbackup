package app

import (
	"context"
	"errors"
	"iosbackup/internal/backupstore"
	"testing"
)

func TestBackupHistoryPolicyPreviewAndApply(t *testing.T) {
	app := historyTestApp(t)
	historyCommand(t, app, "finished", "good", 0, nil)
	if err := app.PerformBackup("CONTROL"); err != nil {
		t.Fatal(err)
	}
	policy := backupstore.Policy{Enabled: true, Count: 1}
	preview, err := app.previewHistoryPolicy(context.Background(), "CONTROL", policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.applyHistoryPolicy(context.Background(), "CONTROL", policy, nil); !errors.Is(err, backupstore.ErrConflict) {
		t.Fatal("shortening without preview accepted", err)
	}
	st, _ := app.backupStorage.deviceState("CONTROL")
	s := app.backupStorage.stores[st.StoreID]
	c, _ := s.Snapshot()
	if err = s.SetPinned(context.Background(), st.LatestPoint, true, c.Revision); err != nil {
		t.Fatal(err)
	}
	if err = app.applyHistoryPolicy(context.Background(), "CONTROL", policy, &preview); !errors.Is(err, backupstore.ErrConflict) {
		t.Fatal("stale preview accepted", err)
	}
	preview, err = app.previewHistoryPolicy(context.Background(), "CONTROL", policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.applyHistoryPolicy(context.Background(), "CONTROL", policy, &preview); err != nil {
		t.Fatal(err)
	}
	if app.configs["CONTROL"].History.Count != 1 {
		t.Fatal("policy not saved")
	}
	if err = app.applyHistoryPolicy(context.Background(), "CONTROL", backupstore.Policy{Count: 1}, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range historyPoints(t, app) {
		if !p.Manual {
			t.Fatal("disable did not preserve point")
		}
	}
	if err = app.applyHistoryPolicy(context.Background(), "CONTROL", policy, nil); err != nil {
		t.Fatal(err)
	}
	next, _ := app.backupStorage.deviceState("CONTROL")
	if next.EpochID == st.EpochID {
		t.Fatal("reenable reused epoch")
	}
}

func TestCalendarRetentionPreviewAndApply(t *testing.T) {
	a := historyTestApp(t)
	a.configs["CONTROL"].History = backupstore.Policy{Enabled: true, Count: 1, Days: 1, Weeks: 1, Months: 1}
	historyCommand(t, a, "finished", "data", 0, nil)
	for i := 0; i < 3; i++ {
		if err := a.PerformBackup("CONTROL"); err != nil {
			t.Fatal(err)
		}
	}
	if len(historyPoints(t, a)) != 3 {
		t.Fatal("same-day backups were not protected")
	}
	p := backupstore.Policy{Enabled: true, Count: 1}
	// Wait for background readers to release the history points before preview.
	m := a.backupIndexManager()
	m.workers.Wait()
	preview, err := a.previewHistoryPolicy(t.Context(), "CONTROL", p)
	if err != nil || preview.Partial || preview.CandidateBytes == 0 {
		t.Fatal(preview, err)
	}
	if err := a.applyHistoryPolicy(t.Context(), "CONTROL", p, nil); !errors.Is(err, backupstore.ErrConflict) {
		t.Fatal("calendar shrink accepted without preview", err)
	}
	if err := a.applyHistoryPolicy(t.Context(), "CONTROL", p, &preview); err != nil {
		t.Fatal(err)
	}
	if len(historyPoints(t, a)) != 1 {
		t.Fatal("cleanup did not match preview")
	}
}
