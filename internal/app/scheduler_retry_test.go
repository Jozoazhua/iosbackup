package app

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAutoBackupRetryWindow(t *testing.T) {
	cfg := backupConfig{StartTime: "18:00", EndTime: "06:00", BackupInterval: 24}
	start := time.Date(2026, 12, 17, 23, 55, 0, 0, beijingLocation)
	for i, wait := range []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute} {
		if !cfg.autoBackupDue(start) {
			t.Fatalf("attempt %d was blocked", i+1)
		}
		end := start.Add(time.Minute)
		cfg.recordAutoFailure(start, end)
		start = end.Add(wait)
		if cfg.autoBackupDue(start.Add(-time.Second)) || !cfg.autoBackupDue(start) {
			t.Fatalf("retry %d should become eligible at %v, got %+v", i+1, start, cfg.AutoRetry)
		}
	}
	cfg.recordAutoFailure(start, start.Add(time.Minute))
	next := time.Date(2026, 12, 18, 18, 0, 0, 0, beijingLocation)
	if cfg.autoBackupDue(next.Add(-13*time.Hour)) || cfg.autoBackupDue(next.Add(-time.Minute)) || !cfg.autoBackupDue(next) {
		t.Fatal("retry budget must reset only in the next window")
	}
	cfg.recordAutoFailure(next, next)
	if cfg.AutoRetry.Failures != 1 || !cfg.AutoRetry.RetryAt.Equal(next.Add(5*time.Minute)) {
		t.Fatalf("new window did not start a new budget: %+v", cfg.AutoRetry)
	}
	cfg.LastBackup = next.Add(-time.Hour)
	if cfg.autoBackupDue(next.Add(time.Hour)) {
		t.Fatal("retry bypassed the normal interval")
	}
}

func TestAutoBackupRetryPersistsAndManualSuccessClears(t *testing.T) {
	app := newBackupControlTestApp(t)
	cfg := app.configs["CONTROL"]
	cfg.AutoBackupEnabled = true
	cfg.StartTime, cfg.EndTime = "00:00", "00:00"
	success := app.backupCommand
	app.backupCommand = func(ctx context.Context, _ string, _ ...string) *execCmd {
		return newExecCmd(ctx, "/bin/sh", "-c", "exit 1")
	}
	if err := app.performBackupWithConnection("CONTROL", "", ""); err == nil {
		t.Fatal("expected automatic failure")
	}
	restart := newApplicationWithRuntime(context.Background(), app.runtimeConfig)
	t.Cleanup(restart.closeBackupIndex)
	if err := restart.loadConfigs(); err != nil {
		t.Fatal(err)
	}
	saved := restart.configs["CONTROL"]
	if saved == nil || saved.AutoRetry.Failures != 1 || saved.retryAllowed(app.nowTime()) {
		t.Fatalf("retry cooldown lost on restart: %+v", saved)
	}
	if job, err := app.beginBackupJob("CONTROL", "", "", true); err == nil {
		app.finishBackupJob(job, context.Canceled)
		t.Fatal("automatic admission ignored cooldown")
	}
	if err := app.PerformBackup("CONTROL"); err == nil || cfg.AutoRetry.Failures != 1 {
		t.Fatal("manual failure changed the automatic budget")
	}
	app.backupCommand = success
	if err := app.PerformBackup("CONTROL"); err != nil {
		t.Fatal(err)
	}
	if err := restart.loadConfigs(); err != nil {
		t.Fatal(err)
	}
	if got := restart.configs["CONTROL"]; got.AutoRetry != (autoBackupRetry{}) || got.LastBackup.IsZero() {
		t.Fatalf("success did not clear the saved cooldown: %+v", got)
	}
}

func TestAutoBackupRetrySkipsDeviceChecks(t *testing.T) {
	app, d, check := automaticPairingTestApp(t)
	cfg := app.configs[d.UDID]
	cfg.recordAutoFailure(app.nowTime(), app.nowTime())
	app.cmdRunner = func(context.Context, string, []string, []string) ([]byte, error) {
		t.Error("unexpected device command during cooldown")
		return nil, errors.New("unexpected command")
	}
	check()
	if app.tryBeginAutoBackupCheck(d.UDID) {
		t.Fatal("cooldown acquired a device check")
	}
	if cfg.AutoRetry.Failures != 1 || app.checkInProgress[d.UDID] {
		t.Fatal("cooldown consumed an attempt or left the device busy")
	}
}

func TestAutoBackupRetryBusyOrStopped(t *testing.T) {
	app := newBackupControlTestApp(t)
	cfg := app.configs["CONTROL"]
	cfg.AutoBackupEnabled = true
	job, err := app.beginBackupJob("CONTROL", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(app.autoBackupCandidates()) != 0 {
		t.Error("running device still scheduled for probing")
	}
	if err := app.stopBackup("CONTROL", job.id); err != nil {
		t.Fatal(err)
	}
	if err := app.runBackupJob(job); !errors.Is(err, errBackupStoppedByUser) {
		t.Fatalf("unexpected stop result: %v", err)
	}
	if cfg.AutoRetry.Failures != 0 || !app.backupHoldUnsafe("CONTROL").Held {
		t.Fatal("manual stop must hold the schedule without consuming a retry")
	}
}

func TestAutoBackupRetryStatus(t *testing.T) {
	cfg := backupConfig{AutoBackupEnabled: true, StartTime: "18:00", EndTime: "06:00"}
	at := time.Date(2026, 12, 17, 23, 59, 0, 0, beijingLocation)
	cfg.recordAutoFailure(at, at)
	if r := cfg.retryStatus(at); r == nil || r.Remaining != 3 || r.RetryAt != "2026-12-18T00:04:00+08:00" {
		t.Fatalf("overnight retry: %+v", r)
	}
	if r := cfg.retryStatus(at.Add(6 * time.Minute)); r == nil || r.Remaining != 3 || r.RetryAt != "" {
		t.Fatalf("retry is eligible but conditions have not been met: %+v", r)
	}
	late := at.Add(6 * time.Hour)
	cfg.recordAutoFailure(late, late)
	if r := cfg.retryStatus(late); r == nil || r.Remaining != 0 || r.RetryAt != "" {
		t.Fatalf("retry would be outside the window: %+v", r)
	}
	if cfg.retryStatus(at.Add(24*time.Hour)) != nil {
		t.Fatal("old window leaked into the next day")
	}
}
