package app

import (
	"context"
	"fmt"
	"time"
)

// DeviceStatus 设备状态信息
type deviceStatus struct {
	UDID             string
	Connection       string // connectionTypeDesc 返回的连接描述，与 device.Connection 一致
	RemoteConnection bool
	IsOnline         bool
}

var autoRetryDelays = [...]time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

type autoBackupRetry struct {
	Window   string    `json:"window"`
	Failures int       `json:"failures"`
	RetryAt  time.Time `json:"retry_at,omitzero"`
}

// 跨午夜的时段归到开始日，避免凌晨重新获得三次重试。
func (cfg backupConfig) windowDay(at time.Time) time.Time {
	if at.Format("15:04") < cfg.StartTime {
		at = at.AddDate(0, 0, -1)
	}
	return at
}

func (cfg backupConfig) windowDate(at time.Time) string {
	return cfg.windowDay(at).Format(time.DateOnly)
}

func (cfg backupConfig) retryAllowed(now time.Time) bool {
	r := cfg.AutoRetry
	return r.Failures == 0 || r.Window != cfg.windowDate(now) ||
		(r.Failures <= len(autoRetryDelays) && !now.Before(r.RetryAt))
}

func (cfg backupConfig) autoBackupDue(now time.Time) bool {
	if !inBackupWindow(now, cfg.StartTime, cfg.EndTime) || !cfg.retryAllowed(now) {
		return false
	}
	switch cfg.ScheduleMode {
	case "weekly":
		if cfg.Weekdays&(1<<cfg.windowDay(now).Weekday()) == 0 {
			return false
		}
		fallthrough
	case "daily":
		return cfg.LastBackup.IsZero() || cfg.windowDate(cfg.LastBackup.In(now.Location())) < cfg.windowDate(now)
	default:
		return now.Sub(cfg.LastBackup) >= time.Duration(cfg.BackupInterval)*time.Hour
	}
}

func (cfg *backupConfig) recordAutoFailure(started, finished time.Time) {
	window := cfg.windowDate(started)
	r := &cfg.AutoRetry
	if r.Window != window {
		*r = autoBackupRetry{Window: window}
	}
	r.Failures++
	r.RetryAt = time.Time{}
	if r.Failures <= len(autoRetryDelays) {
		r.RetryAt = finished.Add(autoRetryDelays[r.Failures-1])
	}
}

// getOnlineDevicesWithStatus 通过双 socket 查询获取在线设备状态（USB 优先）。
// USB 列表来自 usbmuxd2 默认 socket（不加 -n）；网络列表来自 netmuxd socket（-l -n）。
func (app *application) getOnlineDevicesWithStatus() map[string]*deviceStatus {
	usbList, netList := app.listDevicesFromBothSockets()
	merged := mergeDeviceLists(usbList, netList)

	devices := make(map[string]*deviceStatus, len(merged))
	for udid, dev := range merged {
		devices[udid] = &deviceStatus{
			UDID:             udid,
			Connection:       dev.Connection,
			RemoteConnection: dev.remoteConnection,
			IsOnline:         true,
		}
	}
	return devices
}

// autoBackupScheduler 自动备份调度器
func (app *application) autoBackupScheduler(ctx context.Context) {
	interval := app.runtimeConfig.SchedulerInterval
	if interval <= 0 {
		interval = defaultRuntimeConfig().SchedulerInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	app.addLog("SYSTEM", fmt.Sprintf("event=scheduler.started interval=%s", interval))

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		configs := app.autoBackupCandidates()
		now := app.nowTime()
		var onlineDevices map[string]*deviceStatus
		for udid, config := range configs {
			if !config.autoBackupDue(now) {
				continue
			}
			if onlineDevices == nil {
				onlineDevices = app.getOnlineDevicesWithStatus()
			}
			if deviceStatus, exists := onlineDevices[udid]; exists {
				if app.tryBeginAutoBackupCheck(udid) {
					go app.checkAndBackup(udid, *deviceStatus)
				}
			}
		}
	}
}

func (app *application) autoBackupCandidates() map[string]backupConfig {
	app.mu.RLock()
	defer app.mu.RUnlock()
	configs := make(map[string]backupConfig, len(app.configs))
	for udid, config := range app.configs {
		if app.backupInProgress[udid] || app.checkInProgress[udid] {
			continue
		}
		if config != nil && config.AutoBackupEnabled && !app.backupHoldUnsafe(udid).Held && config.RemovedAt == nil && !app.deviceRemovalPending[udid] {
			configs[udid] = *config
		}
	}
	return configs
}

// tryBeginAutoBackupCheck 把最终状态校验与占用合并在同一个锁区间，避免移除和调度的 TOCTOU。
func (app *application) tryBeginAutoBackupCheck(udid string) bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.deviceRemovalBlockedUnsafe(udid) != nil || app.deviceRemovalBusyUnsafe(udid) {
		return false
	}
	config := app.configs[udid]
	if config == nil || !config.AutoBackupEnabled || app.backupHoldUnsafe(udid).Held || !config.autoBackupDue(app.nowTime()) {
		return false
	}
	if app.connectionAdmissionUnsafe(app.devices[udid]) != nil {
		return false
	}
	app.checkInProgress[udid] = true
	return true
}

func (cfg backupConfig) powerAllowed(d *device) bool {
	return (d.BatteryLevel <= 0 || d.BatteryLevel >= cfg.MinBatteryLevel) &&
		(!cfg.OnlyWhenCharging || d.IsCharging)
}

// checkAndBackup 检查并执行备份
func (app *application) checkAndBackup(udid string, deviceStatus deviceStatus) {
	// 确保函数结束时清理检查状态
	defer func() {
		app.mu.Lock()
		delete(app.checkInProgress, udid)
		app.mu.Unlock()
		app.wakeBackupIndex()
	}()

	app.mu.RLock()
	currentConfig := app.configs[udid]
	if app.deviceRemovalBlockedUnsafe(udid) != nil || currentConfig == nil || !currentConfig.AutoBackupEnabled || app.backupHoldUnsafe(udid).Held {
		app.mu.RUnlock()
		return
	}
	config := *currentConfig
	device, exists := app.devices[udid]
	device = cloneDevice(device)
	app.mu.RUnlock()

	if !exists {
		return
	}

	now := app.nowTime()
	if config.LastBackup.IsZero() {
		config.LastBackup = device.LastBackup
	}
	if !config.autoBackupDue(now) {
		return
	}

	// 配对探测前检查是否存在待提交封存副本或不可用存储；
	// 仅对“已打开但处于 ErrUncertain”的库做一次设备独占在线恢复，其余情况静默跳过且不重复刷日志。
	if !app.schedulerSealingReady(udid) {
		return
	}

	// 到期检查先验证信任。离线/超时不触发配对，也不产生备份失败通知。
	device.Connection = deviceStatus.Connection
	device.remoteConnection = deviceStatus.RemoteConnection
	device.IsOnline = deviceStatus.IsOnline
	if !app.checkAutomaticBackupPairing(device) {
		return
	}

	// 获取设备详细信息（电量、充电状态等）
	updatedDevice := app.updateDeviceStatusForBackup(device, deviceStatus)
	if updatedDevice == nil {
		return
	}

	if !config.powerAllowed(updatedDevice) {
		return
	}

	// 执行备份，传递连接方式信息
	sessionID := newBackupSessionID()
	app.addLog(udid, backupSessionLog(sessionID, fmt.Sprintf("event=backup.scheduled connection=%s battery=%d%% charging=%v",
		deviceStatus.Connection, updatedDevice.BatteryLevel, updatedDevice.IsCharging)))

	app.performScheduledBackup(updatedDevice, sessionID)
}

// updateDeviceStatusForBackup 更新设备状态用于备份检查
func (app *application) updateDeviceStatusForBackup(device *device, deviceStatus deviceStatus) *device {
	// 只修改当前 goroutine 拥有的副本；慢命令完成后再短锁提交。
	device.Connection = deviceStatus.Connection
	device.remoteConnection = deviceStatus.RemoteConnection
	device.IsOnline = deviceStatus.IsOnline
	epoch := app.connectionEpoch(device)
	app.getDeviceInfo(device)
	app.mu.Lock()
	if app.connectionEpochUnsafe(device) != epoch || app.connectionAdmissionUnsafe(device) != nil {
		app.mu.Unlock()
		return nil
	}
	if current, ok := app.devices[device.UDID]; ok && !current.PresenceUnknown &&
		current.Connection == deviceStatus.Connection && current.remoteConnection == deviceStatus.RemoteConnection {
		current.Name = device.Name
		current.nameIsFallback = device.nameIsFallback
		current.DeviceType = device.DeviceType
		current.BatteryLevel = device.BatteryLevel
		current.IsCharging = device.IsCharging
	}
	app.mu.Unlock()

	return device
}
