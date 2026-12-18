(function (global) {
  'use strict';
  var doc = global.document, active;
  function t(key) { return global.IOSBKI18n.t(key); }
  function date(value) { return value ? global.IOSBKI18n.formatDate(value) : '—'; }
  function el(tag, text) {
    var node = doc.createElement(tag);
    if (text !== undefined) node.textContent = text;
    return node;
  }
  function group(title) {
    var section = el('section'), list = el('dl');
    section.append(el('h4', t(title)), list);
    active.grid.append(section);
    return list;
  }
  function row(list, label, value) {
    var field = el('dd', value || '—');
    list.append(el('dt', label), field);
    return field;
  }
  function identifier(list, label, value) {
    var field = row(list, label);
    if (!value) return;
    var masked = '•••• ' + (value.length > 4 ? value.slice(-4) : '');
    var text = el('span', masked), toggle = el('button', t('phone.show')), copy = el('button', t('connector.copy'));
    field.className = 'phone-id';
    field.replaceChildren(text, toggle, copy);
    toggle.onclick = function () {
      var show = text.textContent === masked;
      text.textContent = show ? value : masked;
      toggle.textContent = t(show ? 'phone.hide' : 'phone.show');
    };
    copy.onclick = async function () {
      try {
        await global.navigator.clipboard.writeText(value);
      } catch (_) {
        if (!global.fallbackCopyConnectorText(value)) { global.toast('phone.copyFailed',true); return; }
      }
      global.toast('connector.copied');
    };
  }
  function render() {
    var info = active.info;
    active.grid.replaceChildren();
    active.status.textContent = t('phone.' + info.source) + (info.read_at ? ' · ' + date(info.read_at) : '');
    var system = group('phone.system');
    row(system, t('phone.name'), info.name === active.u ? '' : info.name);
    row(system, t('device.model'), info.product);
    row(system, t('phone.hardware'), info.hardware);
    row(system, t('phone.model'), info.model);
    row(system, t('phone.version'), info.version);
    row(system, t('phone.build'), info.build);
    identifier(system, t('phone.serial'), info.serial);
    identifier(system, 'UDID', active.u);

    var storage = group('phone.storage');
    function size(n) { return typeof n === 'number' && n >= 0 ? (n / 1e9).toFixed(1) + ' GB' : '—'; }
    var used = info.capacity > 0 && typeof info.available === 'number' ? info.capacity - info.available : null;
    if (used !== null) {
      var meter = el('progress');
      meter.max = info.capacity; meter.value = used;
      meter.setAttribute('aria-label',t('phone.used'));
      storage.before(meter);
    }
    row(storage, t('phone.disk'), size(info.disk));
    row(storage, t('phone.capacity'), size(info.capacity));
    row(storage, t('phone.used'), size(used));
    row(storage, t('phone.free'), size(info.available));
    if (info.backup) {
      var backup = info.backup;
      row(storage, t('phone.backupSize'), global.formatBackupBytes(backup.size_bytes));
      row(storage, t('phone.encrypted'), yesNo(backup.encrypted));
      if (typeof backup.app_count === 'number') row(storage, t('phone.apps'), String(backup.app_count));
      row(storage, t('phone.indexTime'), date(backup.read_at));
    }
    var power = group('phone.power');
    row(power, t('phone.battery'), typeof info.battery === 'number' ? info.battery + '%' : '');
    row(power, t('phone.external'), yesNo(info.external));
    row(power, t('phone.charging'), yesNo(info.charging));
    active.connection = row(power,t('phone.connection'),t('status.'+info.conn));
    active.seen = row(power,t('phone.seen'),date(info.last_seen));
    active.backup = row(power,t('device.lastBackup'),info.last_backup_at ? date(info.last_backup_at) : t('device.never'));
  }
  function yesNo(value) { return typeof value === 'boolean' ? t(value ? 'phone.yes' : 'phone.no') : '—'; }
  function update(d) {
    if (!active || active.u !== d.udid) return;
    active.latest = d;
    if (!active.info) return;
    var info = active.info;
    info.conn = d.conn; info.last_seen = d.last_seen || info.last_seen; info.last_backup_at = d.last_backup_at;
    active.connection.textContent = t('status.'+info.conn);
    active.seen.textContent = date(info.last_seen);
    active.backup.textContent = info.last_backup_at ? date(info.last_backup_at) : t('device.never');
    if (info.source === 'device' && (d.conn === 'offline' || d.conn === 'unknown')) {
      info.source = 'cached'; delete info.serial; render();
    }
  }
  async function refresh() {
    var view = active;
    view.latest = null;
    view.refresh.disabled = true;
    view.status.textContent = t('phone.loading');
    view.controller = new AbortController();
    try {
      var response = await global.csrfFetch('/api/phone-info/'+encodeURIComponent(view.u), {method:'POST',signal:view.controller.signal});
      if (!response.ok) throw new Error();
      var info = await response.json();
      if (active !== view) return;
      view.info = info;
      render();
      if (view.latest) update(view.latest);
    } catch (_) {
      if (view === active) view.status.textContent = t('phone.failed');
    } finally { if (view === active) view.refresh.disabled = false; }
  }
  function open(u) {
    active = {u:u, grid:doc.getElementById('phoneGrid-'+u), status:doc.getElementById('phoneStatus-'+u), refresh:doc.getElementById('phoneRefresh-'+u)};
    active.refresh.onclick = refresh;
    refresh();
  }
  function close() {
    if (!active) return;
    active.controller.abort();
    active.grid.replaceChildren();
    active = null;
  }
  global.addEventListener('iosbk:localechange',function () { if (active && active.info) render(); });
  global.IOSBKPhone = {open:open, close:close, update:update};
})(window);
