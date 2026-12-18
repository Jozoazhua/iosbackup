package app

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestScheduleModesOvernight(t *testing.T) {
	cfg := backupConfig{ScheduleMode: "weekly", Weekdays: 1<<time.Monday | 1<<time.Wednesday, StartTime: "22:00", EndTime: "06:00", BackupInterval: 24}
	mon := time.Date(2026, 12, 14, 22, 0, 0, 0, beijingLocation)
	for hours, want := range map[int]bool{-1: false, 0: true, 5: true, 8: false, 24: false, 48: true, 52: true, 56: false} {
		if got := cfg.autoBackupDue(mon.Add(time.Duration(hours) * time.Hour)); got != want {
			t.Errorf("Monday + %dh got %v", hours, got)
		}
	}
	cfg.LastBackup = mon.Add(4 * time.Hour).UTC()
	if cfg.autoBackupDue(mon.Add(5 * time.Hour)) {
		t.Fatal("duplicate after midnight")
	}
	cfg.ScheduleMode = "daily"
	tue := mon.AddDate(0, 0, 1)
	if !cfg.autoBackupDue(tue) {
		t.Fatal("late success should not shift next window")
	}
	cfg.recordAutoFailure(tue, tue)
	if cfg.autoBackupDue(tue.Add(time.Minute)) || !cfg.autoBackupDue(tue.Add(5*time.Minute)) {
		t.Fatal("retry delay ignored")
	}
	for _, mode := range []string{"", "interval"} {
		cfg.ScheduleMode = mode
		if cfg.autoBackupDue(tue.Add(3*time.Hour)) || !cfg.autoBackupDue(tue.Add(4*time.Hour)) {
			t.Fatalf("interval lost for %q", mode)
		}
	}
}

func TestScheduleModeSettings(t *testing.T) {
	app, cfg := newDeviceRemovalTestApp(t, "PHONE")
	if defaults := app.defaultBackupConfig("NEW", ""); defaults.ScheduleMode != "daily" || defaults.StartTime != "22:00" || defaults.AutoBackupEnabled {
		t.Fatal(defaults)
	}
	app.applyBackupConfigDefaults(&cfg)
	if cfg.ScheduleMode != "" {
		t.Fatal("legacy interval migrated")
	}
	root := []string{cfg.BackupDirectory}
	for _, tc := range []struct {
		mode  string
		mask  int
		valid bool
	}{{"weekly", 0, false}, {"weekly", 128, false}, {"weekly", -1, false}, {"weekly", 127, true}, {"invalid", 0, false}, {"daily", 0, true}, {"interval", 0, true}} {
		cfg.ScheduleMode, cfg.Weekdays = tc.mode, tc.mask
		if (validateBackupConfig(cfg, root) == nil) != tc.valid {
			t.Errorf("validation: %+v", tc)
		}
	}
	if err := mergeBackupConfig(&cfg, map[string]json.RawMessage{"schedule_mode": []byte(`"weekly"`), "weekdays": []byte("42")}); err != nil {
		t.Fatal(err)
	}
	if err := app.configStore.Put(cfg); err != nil {
		t.Fatal(err)
	}
	if err := app.loadConfigs(); err != nil {
		t.Fatal(err)
	}
	if got := app.configs["PHONE"]; got.ScheduleMode != "weekly" || got.Weekdays != 42 || got.BackupInterval != 24 {
		t.Fatalf("round trip: %+v", got)
	}
}

func TestSaveScheduleValidation(t *testing.T) {
	app, old := newDeviceRemovalTestApp(t, "PHONE")
	for _, body := range []string{`{"schedule_mode":"weekly","weekdays":0}`, `{"schedule_mode":"interval","backup_interval":0}`, `{"schedule_mode":"interval","backup_interval":721}`, `{"schedule_mode":"bad"}`, `{"phone_snapshot":{}}`} {
		w := httptest.NewRecorder()
		app.handleSaveConfig(w, httptest.NewRequest("POST", "/api/save-config/PHONE", strings.NewReader(body)))
		if w.Code != 400 || *app.configs["PHONE"] != old {
			t.Fatalf("accepted invalid schedule %s: %d", body, w.Code)
		}
	}
	w := httptest.NewRecorder()
	app.handleSaveConfig(w, httptest.NewRequest("POST", "/api/save-config/PHONE", strings.NewReader(`{"schedule_mode":"weekly","weekdays":10}`)))
	got := app.configs["PHONE"]
	if w.Code != 200 || got.ScheduleMode != "weekly" || got.Weekdays != 10 || got.NetworkAddress != old.NetworkAddress || got.LastBackup != old.LastBackup {
		t.Fatalf("schedule update: %d %+v", w.Code, got)
	}
}
