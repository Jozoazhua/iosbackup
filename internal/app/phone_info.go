package app

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"iosbackup/internal/i18n"
)

// 仅持久化展示所需的字段。序列号和原始 lockdownd 字典不进入配置、日志或状态推送。
type phoneSnapshot struct {
	ReadAt    time.Time `json:"read_at,omitzero"`
	Product   string    `json:"product,omitempty"`
	Hardware  string    `json:"hardware,omitempty"`
	Model     string    `json:"model,omitempty"`
	Version   string    `json:"version,omitempty"`
	Build     string    `json:"build,omitempty"`
	Disk      int64     `json:"disk,omitempty"`
	Capacity  int64     `json:"capacity,omitempty"`
	Available *int64    `json:"available,omitempty"`
	Battery   *int64    `json:"battery,omitempty"`
	External  *bool     `json:"external,omitempty"`
	Charging  *bool     `json:"charging,omitempty"`
}

type phoneInfo struct {
	phoneSnapshot
	Source     string               `json:"source"`
	Name       string               `json:"name"`
	Connection string               `json:"conn"`
	LastSeen   string               `json:"last_seen,omitempty"`
	LastBackup string               `json:"last_backup_at,omitempty"`
	Backup     *backupIndexOverview `json:"backup,omitempty"`
	Serial     string               `json:"serial,omitempty"`
}

func (app *application) handlePhoneInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, i18n.MethodNotAllowed)
		return
	}
	if !csrfOK(r) {
		writeError(w, http.StatusForbidden, i18n.CSRFRequired)
		return
	}
	u := extractUDIDFromPath(r.URL.Path, "/api/phone-info/")
	if u == "" {
		writeError(w, http.StatusBadRequest, i18n.InvalidUDID)
		return
	}
	app.mu.RLock()
	if app.deviceRemovalBlockedUnsafe(u) != nil || app.configs[u] == nil {
		app.mu.RUnlock()
		writeError(w, http.StatusNotFound, i18n.DeviceNotFound)
		return
	}
	cfg := *app.configs[u]
	d := cloneDevice(app.devices[u])
	busy := app.deviceRemovalBusyUnsafe(u)
	app.mu.RUnlock()

	info := phoneInfo{phoneSnapshot: cfg.Phone, Source: "cached", Name: cfg.Name, Connection: "offline", LastBackup: app.formatTimestamp(cfg.LastBackup)}
	if d != nil {
		info.Connection = connCode(d)
		if d.knownName() != "" {
			info.Name = d.knownName()
		}
		info.LastSeen = app.formatTimestamp(d.LastSeen)
		if d.IsOnline && !d.PresenceUnknown && !busy {
			if snapshot, serial := app.readPhone(r.Context(), d); !snapshot.ReadAt.IsZero() {
				info.phoneSnapshot, info.Serial, info.Source = snapshot, serial, "device"
				app.savePhoneSnapshot(u, snapshot)
			}
		}
	}
	if info.LastSeen == "" && !info.ReadAt.IsZero() {
		info.LastSeen = app.formatTimestamp(info.ReadAt)
	}
	if info.ReadAt.IsZero() {
		info.Source = "unknown"
	}
	if !busy {
		app.fillPhoneFromBackup(r.Context(), cfg, &info)
	}
	if info.Product == "" {
		info.Product = cfg.DeviceType
		if d != nil && d.DeviceType != "" {
			info.Product = d.DeviceType
		}
	}
	writeJSON(w, http.StatusOK, info)
}

func (app *application) readPhone(ctx context.Context, d *device) (phoneSnapshot, string) {
	release, err := app.beginConnectionTask(d)
	if err != nil {
		return phoneSnapshot{}, ""
	}
	defer release()
	epoch := app.connectionEpoch(d)
	query := func(args ...string) map[string]any {
		raw, err := app.runIdeviceCmd(ctx, cmdKindShort, d, cmdIdeviceInfo, args...)
		if err != nil {
			return nil
		}
		values, _ := plistReadLimit(1<<20).parseBackupPlist(ctx, raw, nil)
		return values
	}
	base := query("-x")
	var s phoneSnapshot
	s.Product, _ = base["ProductType"].(string)
	s.Version, _ = base["ProductVersion"].(string)
	if s.Product == "" && s.Version == "" {
		return phoneSnapshot{}, ""
	}
	s.Build, _ = base["BuildVersion"].(string)
	s.Hardware, _ = base["HardwareModel"].(string)
	s.Model, _ = base["ModelNumber"].(string)
	serial, _ := base["SerialNumber"].(string)

	disk := query("-x", "-q", "com.apple.disk_usage")
	s.Disk, _ = disk["TotalDiskCapacity"].(int64)
	s.Capacity, _ = disk["TotalDataCapacity"].(int64)
	if free, ok := disk["TotalDataAvailable"].(int64); ok && free >= 0 && s.Capacity > 0 && free <= s.Capacity {
		s.Available = &free
	}
	power := query("-x", "-q", "com.apple.mobile.battery")
	if level, ok := power["BatteryCurrentCapacity"].(int64); ok && level >= 0 && level <= 100 {
		s.Battery = &level
	}
	if external, ok := power["ExternalConnected"].(bool); ok {
		s.External = &external
	}
	if charging, ok := power["BatteryIsCharging"].(bool); ok {
		s.Charging = &charging
	}
	if ctx.Err() != nil || epoch != app.connectionEpoch(d) {
		return phoneSnapshot{}, ""
	}
	s.ReadAt = app.nowTime()
	return s, serial
}

func (app *application) savePhoneSnapshot(u string, s phoneSnapshot) {
	app.configPersistMu.Lock()
	defer app.configPersistMu.Unlock()
	app.mu.RLock()
	cfg := cloneBackupConfig(app.configs[u])
	app.mu.RUnlock()
	if cfg == nil || cfg.RemovedAt != nil || !cfg.Phone.ReadAt.Before(s.ReadAt) {
		return
	}
	cfg.Phone = s
	if err := app.configStore.Put(*cfg); err != nil {
		app.addWarnLog(u, "event=phone.snapshot_save_failed")
		return
	}
	app.mu.Lock()
	app.configs[u].Phone = s
	app.mu.Unlock()
}

// 首次打开时设备可能已离线。只读当前备份的 Info.plist，无需解密文件清单。
func (app *application) fillPhoneFromBackup(ctx context.Context, cfg backupConfig, info *phoneInfo) {
	dir, release, err := app.acquireHistoryRead(cfg.UDID, cfg.BackupDirectory)
	if err != nil {
		return
	}
	defer release()
	src, err := locateBackupIndexSourceAt(ctx, cfg.UDID, dir)
	if err != nil {
		return
	}
	// 历史存储的实际路径可能不同，索引键仍按设备配置目录计算。跳过 CSV 校验与文件扫描。
	if base, err := filepath.Abs(cfg.BackupDirectory); err == nil {
		src.Key = indexDigest(base + "\x00" + cfg.UDID)
		info.Backup = app.backupIndexManager().store.cachedOverview(src)
	}
	if !info.ReadAt.IsZero() {
		return
	}
	root, err := openBackupIndexRoot(src)
	if err != nil {
		return
	}
	defer root.Close()
	values, err := app.plistLimit().readPlist(ctx, root, "Info.plist", nil)
	if err != nil {
		return
	}
	info.Source = "backup"
	info.Product, _ = values["Product Type"].(string)
	info.Version, _ = values["Product Version"].(string)
	info.Build, _ = values["Build Version"].(string)
	info.ReadAt, _ = values["Last Backup Date"].(time.Time)
}
