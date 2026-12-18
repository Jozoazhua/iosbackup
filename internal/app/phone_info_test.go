package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func phoneResponse(t *testing.T, app *application) phoneInfo {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/phone-info/PHONE", nil)
	r.Header.Set(csrfHeader, "test")
	w := httptest.NewRecorder()
	app.handlePhoneInfo(w, r)
	var out phoneInfo
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &out) != nil || strings.Contains(w.Body.String(), "PRIVATE") {
		t.Fatalf("unexpected phone response %d %s", w.Code, w.Body.String())
	}
	return out
}

func TestPhoneInfoSnapshot(t *testing.T) {
	app, _ := newDeviceRemovalTestApp(t, "PHONE")
	calls := 0
	app.devices["PHONE"].Connection = connectionTypeDesc(connectTypeNetwork)
	app.cmdRunner = func(_ context.Context, bin string, args, env []string) ([]byte, error) {
		calls++
		cmd := strings.Join(args, " ")
		if bin != cmdIdeviceInfo || !strings.Contains(cmd, "-n") || !strings.Contains(cmd, "-x") || !strings.Contains(cmd, "-u PHONE") {
			t.Fatal(cmd)
		}
		fields := `<key>ProductType</key><string>iPhone14,4</string><key>ProductVersion</key><string>18.1</string><key>SerialNumber</key><string>SENSITIVE</string><key>PhoneNumber</key><string>PRIVATE</string>`
		if strings.Contains(cmd, "disk_usage") {
			fields = `<key>TotalDataCapacity</key><integer>1200</integer><key>TotalDataAvailable</key><integer>0</integer>`
		}
		if strings.Contains(cmd, "mobile.battery") {
			fields = `<key>BatteryCurrentCapacity</key><integer>0</integer><key>BatteryIsCharging</key><false/><key>ExternalConnected</key><true/>`
		}
		return []byte("<plist><dict>" + fields + "</dict></plist>"), nil
	}
	v := phoneResponse(t, app)
	if calls != 3 || v.Serial != "SENSITIVE" || v.Source != "device" || v.Version != "18.1" || v.Battery == nil || *v.Battery != 0 || v.Charging == nil || *v.Charging || v.External == nil || !*v.External || v.Available == nil || *v.Available != 0 || v.Capacity != 1200 {
		t.Fatalf("unexpected live snapshot %+v", v)
	}
	if err := app.loadConfigs(); err != nil {
		t.Fatal(err)
	}
	app.devices["PHONE"].IsOnline = false
	cached := phoneResponse(t, app)
	if calls != 3 || cached.Source != "cached" || !cached.ReadAt.Equal(v.ReadAt) || cached.Serial != "" || cached.Version != "18.1" {
		t.Fatalf("unexpected cached snapshot %+v", cached)
	}
	saved, _ := json.Marshal(app.configs["PHONE"])
	status, _ := json.Marshal(app.buildStatusSnapshot())
	if strings.Contains(string(saved)+string(status), "SENSITIVE") || strings.Contains(string(saved), "PRIVATE") {
		t.Fatal("private fields persisted or broadcast")
	}
	app.devices["PHONE"].IsOnline = true
	app.cmdRunner = func(context.Context, string, []string, []string) ([]byte, error) { return nil, errors.New("PRIVATE") }
	if v := phoneResponse(t, app); v.Source != "cached" || v.Serial != "" {
		t.Fatalf("failed probe should reuse snapshot: %+v", v)
	}
}

func TestPhoneInfoFromOfflineBackup(t *testing.T) {
	app, cfg := newDeviceRemovalTestApp(t, "PHONE")
	delete(app.devices, "PHONE")
	dir := filepath.Join(cfg.BackupDirectory, "PHONE")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeIndexFixture(t, dir, "Info.plist", `<plist><dict><key>Product Version</key><string>17.2</string><key>Build Version</key><string>ABC</string><key>Serial Number</key><string>PRIVATE</string><key>Installed Applications</key><array><string>PRIVATE</string></array><key>Last Backup Date</key><date>2026-01-02T10:00:00Z</date></dict></plist>`)
	writeIndexFixture(t, dir, "Manifest.plist", `<plist><dict><key>IsEncrypted</key><true/></dict></plist>`)
	src, err := app.resolveBackupIndexSource(t.Context(), "PHONE")
	if err != nil {
		t.Fatal(err)
	}
	overview, err := app.plistLimit().readBackupIndexOverview(t.Context(), src, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := app.backupIndexManager().store
	if _, err = store.publish(src, overview, nil, errors.New("no list")); err != nil {
		t.Fatal(err)
	}
	v := phoneResponse(t, app)
	if v.Source != "backup" || v.ReadAt.IsZero() || v.Version != "17.2" || v.Build != "ABC" || v.Serial != "" || v.Battery != nil || v.Backup == nil || v.Backup.AppCount == nil || *v.Backup.AppCount != 1 || v.Backup.Encrypted == nil || !*v.Backup.Encrypted {
		t.Fatalf("wrong backup info %+v", v)
	}
}

func TestPhoneInfoAccess(t *testing.T) {
	app, _ := newDeviceRemovalTestApp(t, "PHONE")
	for _, tc := range []struct {
		method, id string
		status     int
	}{{"GET", "PHONE", 405}, {"POST", "PHONE", 403}, {"POST", "MISSING", 404}} {
		r := httptest.NewRequest(tc.method, "/api/phone-info/"+tc.id, nil)
		if tc.status == 404 {
			r.Header.Set(csrfHeader, "test")
		}
		w := httptest.NewRecorder()
		app.handlePhoneInfo(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s: %d", tc.method, tc.id, w.Code)
		}
	}
}
