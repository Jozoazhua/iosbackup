/* 本地备份浏览器：读取状态与设备连接状态相互独立。 */
(function (root, factory) {
  var api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.IOSBKBackupBrowser = api;
})(typeof window !== 'undefined' ? window : globalThis, function () {
  'use strict';
  var PAGE_SIZE = 200;
  function validDate(value) { return !!value && !/^0001-/.test(value) && Number.isFinite(new Date(value).getTime()); }
  function busy(data) { return !!data && ['queued', 'running'].indexOf((data.refresh || {}).state) >= 0; }
  function classify(data, requestError) {
    var o = (data || {}).overview || {}, l = (data || {}).file_list || {}, r = (data || {}).refresh || {};
    var hasData = o.status === 'available' || l.status === 'available';
    if (requestError) return hasData ? 'failed' : 'firstFailed';
    if (busy(data)) return hasData ? 'refreshing' : 'first';
    if ([o.message_code, l.message_code, r.message_code].indexOf('api.backup_index_unavailable') >= 0) return 'unavailable';
    if (o.encrypted === true && o.status === 'available') {
      if (data.encrypted_analysis) return 'encryptedReady';
      if (r.state === 'failed' && (l.message_code || r.message_code)) return 'encryptedFailed';
    }
    if (l.status === 'unsupported') return o.status === 'available' ? 'encrypted' : 'firstFailed';
    if (o.encrypted === true && l.status === 'available' && l.freshness !== 'current') return 'encryptedCached';
    if (o.status === 'missing' && o.message_code === 'api.backup_index_missing' && l.status === 'missing') return 'empty';
    if (r.state === 'failed' || o.status === 'unavailable' || l.status === 'unavailable') return hasData ? 'failed' : 'firstFailed';
    return hasData ? 'offlineReady' : 'first';
  }
  function csvURL(udid, data) {
    var l = (data || {}).file_list || {};
    return l.status === 'available' && l.complete && l.csv_available && data.revision ? '/api/backup-index/' + encodeURIComponent(udid) + '?format=csv&revision=' + encodeURIComponent(data.revision) : '';
  }
  function recordText(record) { return record.fields ? record.fields.join(',  ') : (record.relative_path || '') + '\n' + (record.domain || '') + '\n' + (record.file_id || ''); }
  function view(state) {
    var data = state.snapshot || {}, o = data.overview || {}, l = data.file_list || {};
    var entries = l.status === 'available' ? (l.entries || []).slice(0, 5000) : [];
    var query = (state.query || '').trim().toLocaleLowerCase();
    var filtered = query ? entries.filter(function (r) { return recordText(r).toLocaleLowerCase().indexOf(query) >= 0; }) : entries;
    var pages = Math.max(1, Math.ceil(filtered.length / PAGE_SIZE));
    var page = Math.max(0, Math.min(state.page || 0, pages - 1));
    return {scenario: state.posting ? (o.status === 'available' || l.status === 'available' ? 'refreshing' : 'first') : classify(data, state.requestError), busy: !!state.posting || (!state.requestError && busy(data)), rows: filtered.slice(page * PAGE_SIZE, (page + 1) * PAGE_SIZE), loaded: entries.length, matches: filtered.length, page: page, pages: pages,
      size: o.status === 'available' && Number.isFinite(o.size_bytes) ? o.size_bytes : null,
      count: l.status === 'available' && Number.isFinite(l.entry_count) ? l.entry_count : null,
      encrypted: o.status === 'available' && typeof o.encrypted === 'boolean' ? o.encrypted : null,
      stale: (o.status === 'available' && o.freshness !== 'current') || (l.status === 'available' && l.freshness !== 'current')};
  }
  function create(options) {
    var states = Object.create(null);
    function state(id) { return states[id] || (states[id] = {snapshot: null, query: '', page: 0, open: false, sequence: 0, active: 0, timer: null, source: '', signal: '', pending: false, requestError: false, posting: false}); }
    function visible(id) { return state(id).open && (!options.isVisible || options.isVisible(id)); }
    function stop(s) { if (s.timer !== null) options.clearTimeout(s.timer); s.timer = null; }
    function render(id) { options.render(id, state(id)); }
    function schedule(id) {
      var s = state(id); stop(s);
      if (visible(id) && !s.requestError && busy(s.snapshot) && !s.active) s.timer = options.setTimeout(function () { s.timer = null; if (visible(id)) load(id); }, 3000);
    }
    function clearSource(id, source) {
      var s = state(id); stop(s); s.sequence++; s.active = 0; s.snapshot = null; s.query = ''; s.page = 0; s.source = source || ''; s.requestError = false; s.posting = false; s.pending = false; render(id);
    }
    function load(id, method) {
      var s = state(id); stop(s); var seq = ++s.sequence, source = s.source, signal = s.signal;
      s.active = seq; s.requestError = false; s.posting = method === 'POST'; render(id);
      return Promise.resolve().then(function () { return options.fetch('/api/backup-index/' + encodeURIComponent(id), {method: method || 'GET'}); }).then(function (response) {
        if (!response.ok) throw new Error('backup index request failed');
        return response.json();
      }).then(function (data) {
        if (s.sequence !== seq || (source && s.source !== source) || signal !== s.signal) return;
        if (!data || !data.overview || !data.file_list || !data.source_key) throw new Error('invalid backup index response');
        if (s.source && data.source_key !== s.source) { s.query = ''; s.page = 0; }
        s.source = data.source_key; s.snapshot = data; s.requestError = false; s.page = view(s).page;
      }).catch(function () { if (s.sequence === seq) s.requestError = true; }).finally(function () {
        if (s.sequence !== seq) return;
        s.active = 0; s.posting = false; render(id);
        if (s.pending && visible(id)) { s.pending = false; load(id); } else schedule(id);
      });
    }
    function notify(id, signal) {
      var s = state(id); if (!signal) return;
      var key = JSON.stringify(signal);
      if (key === s.signal) return;
      s.signal = key;
      if (signal.source_key && signal.source_key !== s.source) clearSource(id, signal.source_key);
      if (!visible(id)) return;
      if (s.active) s.pending = true; else load(id);
    }
    return {state: state, load: load, notify: notify,
      open: function (id) { var s = state(id); s.open = true; return load(id); },
      close: function (id) { var s = state(id); s.open = false; s.pending = false; stop(s); },
      refresh: function (id) { return load(id, 'POST'); },
      invalidate: function (id) { clearSource(id, ''); if (visible(id)) return load(id); },
      search: function (id, value) { var s = state(id); s.query = value || ''; s.page = 0; render(id); },
      page: function (id, delta) { var s = state(id); s.page += delta; s.page = view(s).page; render(id); },
      rerender: function () { Object.keys(states).forEach(function(id){var s=state(id);if(s.snapshot||s.open||s.sequence)render(id);}); },
      reconnect: function () { Object.keys(states).forEach(function (id) { if (visible(id)) { if (state(id).active) state(id).pending = true; else load(id); } }); },
      visibilityChanged: function () { Object.keys(states).forEach(function (id) { if (!visible(id)) stop(state(id)); else if (!state(id).active) load(id); }); }
    };
  }
  function domRenderer(options) {
    var doc = options.document, tr = options.tr;
    function node(id, name) { return doc.getElementById(name + '-' + id); }
    function set(id, name, value) { var n = node(id, name); if (n) n.textContent = value; }
    function date(value) { return validDate(value) ? options.formatDate(value) : tr('bindex.notRead'); }
    var locale, countFormat, sizeFormat;
    function number(value) { return countFormat.format(value); }
    function size(value) { if (value === null) return '—'; var units = ['B', 'KB', 'MB', 'GB', 'TB'], n = 0; while (value >= 1024 && n < units.length - 1) { value /= 1024; n++; } return sizeFormat.format(value) + ' ' + units[n]; }
    function fileRow(parent, domain, path, amount) {
      var item = doc.createElement('details'), summary = doc.createElement('summary');
      var filename = doc.createElement('span'), meta = doc.createElement('span'), full = doc.createElement('div');
      item.className = 'backup-file-detail';
      summary.className = 'backup-file-row';
      filename.className = 'backup-file-path';
      filename.textContent = path.split('/').pop() || path;
      meta.className = 'backup-file-domain';
      meta.textContent = amount || domain;
      full.className = 'backup-file-full';
      full.textContent = domain + '/' + path;
      summary.appendChild(filename); summary.appendChild(meta);
      item.appendChild(summary); item.appendChild(full); parent.appendChild(item);
    }
    var renderedAnalysis = new WeakMap();
    function renderAnalysis(id, data) {
      var section = node(id, 'bkAnalysis'), list = data.file_list || {};
      if (!section) return;
      var encrypted = (data.overview || {}).encrypted === true;
      var available = list.complete && list.status === 'available';
      var visible = encrypted ? !!data.encrypted_analysis : available && list.format === 'manifest-v1';
      var analysis = visible && (encrypted ? data.encrypted_analysis : list.analysis);
      var previous = renderedAnalysis.get(section), groups = data.analysis_groups || {};
      var sameSource = previous && previous.source === data.source_key && previous.encrypted === encrypted;
      if (sameSource && previous.analysis === analysis && previous.locale === options.locale() && previous.available === available && previous.revision === data.revision) return;
      var ui = {analysis:analysis, locale:options.locale(), source:data.source_key, encrypted:encrypted, available:available,
        tab:sameSource ? previous.tab : 'Categories', group:sameSource && previous.revision === data.revision ? previous.group : '', revision:data.revision};
      renderedAnalysis.set(section, ui);
      var categories = node(id, 'bkCategories'), apps = node(id, 'bkApps'), largest = node(id, 'bkLargest');
      var search = node(id, 'bkAppSearch'), breakdown = node(id, 'bkBreakdown'), back = node(id, 'bkGroupBack');
      var percent = new Intl.NumberFormat(options.locale(), {style:'percent', maximumFractionDigits:1});
      var panels = {Categories:'bkCategoryPanel', Apps:'bkAppsPanel', Largest:'bkLargestPanel', Files:'bkFileSection'};
      function hide(name, hidden) { node(id, name).classList.toggle('hidden', !!hidden); }
      hide('bkAnalysis', !visible);
      hide('bkTabs', !analysis);
      hide('bkGroup', true);
      hide('bkCategoryPanel', false);
      hide('bkTabFiles', !available);
      hide('bkFileSection', encrypted && list.status === 'unsupported');
      [categories, apps, largest, breakdown, node(id,'bkGroupFiles')].forEach(function (el) { el.replaceChildren(); });
      if (!sameSource || !analysis) search.value = '';
      search.oninput = back.onclick = null;
      set(id, 'bkGroupTitle', ''); set(id, 'bkGroupNote', ''); back.textContent = '';
      set(id, 'bkAnalysisTotal', '');
      set(id, 'bkAnalysisNote', tr(analysis ? 'bindex.analysisNote' : 'bindex.analysisRefresh'));
      if (!analysis) {
        hide('bkAppsPanel', true); hide('bkLargestPanel', true);
        Object.keys(panels).forEach(function (key) { node(id, 'bkTab' + key).onclick = null; });
        return;
      }
      function usage(group) {
        var known = group.unknown === group.files && group.files ? null : group.bytes;
        var text = tr('bindex.usage', {count: number(group.files), size: size(known)});
        return group.unknown ? text + ' · ' + tr('bindex.unknownSize', {count: number(group.unknown)}) : text;
      }
      function showTab(key) {
        ui.tab = key; ui.group = '';
        hide('bkGroup', true);
        Object.keys(panels).forEach(function (name) {
          hide(panels[name], name !== key);
          node(id,'bkTab' + name).setAttribute('aria-pressed', String(name === key));
        });
      }
      Object.keys(panels).forEach(function (key) {
        node(id,'bkTab' + key).onclick = function () { showTab(key); };
      });
      var selected = ui.group;
      showTab(ui.tab === 'Files' && !available ? 'Categories' : ui.tab);
      function showFiles(parent, files) {
        parent.replaceChildren();
        (files || []).forEach(function (f) { fileRow(parent, f.domain, f.path, size(f.bytes)); });
        if (!files || !files.length) parent.textContent = tr('bindex.noSizedFiles');
      }
      function openGroup(group, label, origin) {
        var dialog = section.closest && section.closest('dialog');
        var detail = groups[group.name], scroll = dialog && dialog.scrollTop;
        ui.group = group.name;
        hide(panels[ui.tab], true); hide('bkGroup', false);
        set(id, 'bkGroupTitle', label);
        set(id, 'bkGroupNote', usage(group) + ' · ' + tr(detail ? 'bindex.groupFiles' : 'bindex.analysisRefresh', {count:(detail && detail.files || []).length}));
        var files = node(id, 'bkGroupFiles');
        files.replaceChildren();
        if (detail) showFiles(files, detail.files);
        back.textContent = '‹ ' + tr(ui.tab === 'Apps' ? 'bindex.apps' : 'bindex.categories');
        back.onclick = function () {
          showTab(ui.tab);
          if (dialog) dialog.scrollTop = scroll;
          origin.focus({preventScroll:true});
        };
        if (dialog) dialog.scrollTop = 0;
        back.focus({preventScroll:true});
      }
      function groupRow(parent, group, label, sub, color) {
        var row = doc.createElement('button'), name = doc.createElement('span'), amount = doc.createElement('span');
        row.type = 'button'; row.className = 'backup-analysis-row';
        name.textContent = label;
        if (sub) { var caption = doc.createElement('small'); caption.textContent = sub; name.appendChild(caption); }
        amount.textContent = usage(group);
        row.appendChild(name); row.appendChild(amount);
        if (group.bytes > 0 && analysis.bytes > 0) {
          var ratio = group.bytes / analysis.bytes;
          var share = doc.createElement('span');
          share.textContent = ratio < 0.001 ? '<' + percent.format(0.001) : percent.format(ratio);
          share.className = 'backup-share';
          row.appendChild(share);
          var bar = doc.createElement('span'); bar.className = 'backup-analysis-bar';
          bar.style.width = (100 * ratio) + '%'; bar.style.backgroundColor = color;
          row.appendChild(bar);
        }
        row.onclick = function () { openGroup(group, label, row); };
        parent.appendChild(row);
        if (selected === group.name) { selected = ''; row.onclick(); }
      }
      set(id, 'bkAnalysisTotal', usage(analysis));
      if (!analysis.categories.length) categories.textContent = tr('bindex.emptyAnalysis');
      analysis.categories.forEach(function (group, i) {
        var color = 'var(--bk-color-' + (i % 6) + ')';
        if (group.bytes > 0) {
          var segment = doc.createElement('span');
          segment.style.flexGrow = group.bytes; segment.style.backgroundColor = color;
          breakdown.appendChild(segment);
        }
        groupRow(categories, group, tr('bindex.category.' + group.name), '', color);
      });
      set(id, 'bkAppsNote', tr('bindex.appsNote') + (analysis.apps_truncated ? ' ' + tr('bindex.appsTruncated') : ''));
      search.oninput = function () {
        var query = search.value.trim().toLowerCase(), found = false;
        apps.replaceChildren();
        analysis.apps.forEach(function (group) {
          var name = (groups[group.name] || {}).display_name || '', bundle = group.name.replace(/^AppDomain-/, '');
          if (!(group.name + ' ' + name).toLowerCase().includes(query)) return;
          found = true;
          groupRow(apps, group, name || bundle, name ? bundle : '', 'var(--bk-color-0)');
        });
        if (!found) apps.textContent = tr('bindex.noApps');
      };
      search.oninput();
      showFiles(largest, analysis.largest);
    }
    return function (id, state) {
      if (!countFormat || locale !== options.locale()) {
        locale = options.locale();
        countFormat = new Intl.NumberFormat(locale);
        sizeFormat = new Intl.NumberFormat(locale, {maximumFractionDigits:1});
      }
      var vm = view(state), data = state.snapshot || {}, o = data.overview || {}, l = data.file_list || {};
      renderAnalysis(id, data);
      var encryptedUnavailable=vm.encrypted===true&&l.status==='unsupported',check=node(id,'currentCheck'),checkExplains=!!(check&&check.classList.contains&&!check.classList.contains('hidden'));
      ['bkCountMetric'].forEach(function(name){var n=node(id,name);if(n)n.classList.toggle('hidden',encryptedUnavailable);});
      var metrics=node(id,'bkMetrics');if(metrics)metrics.classList.toggle('no-file-count',encryptedUnavailable);
      var device = node(id,'bkDevice');
      if (device) {
        if (!device.dataset.fallback) device.dataset.fallback = device.textContent || '';
        device.textContent = o.device_name || device.dataset.fallback;
      }
      set(id, 'bkSize', size(vm.size)); set(id, 'bkCount', vm.count === null ? '—' : number(vm.count));
      set(id, 'bkEnc', vm.encrypted === null ? '—' : tr(vm.encrypted ? 'bindex.encryptedYes' : 'bindex.encryptedNo'));
      set(id, 'bkLatest', validDate(data.last_backup_at) ? options.formatDate(data.last_backup_at) : tr('bindex.noRecord'));
      set(id, 'bkStatusTitle', tr('bindex.' + vm.scenario + 'Title'));
      var conciseEncrypted=encryptedUnavailable&&checkExplains&&vm.scenario==='encrypted';
      set(id, 'bkStatusBody', conciseEncrypted?(vm.stale?tr('bindex.previousRead'):''):tr('bindex.' + vm.scenario + 'Body'));
      var status = node(id, 'bkStatus'); if (status) { status.dataset.state = vm.scenario; status.setAttribute('aria-busy', String(vm.busy));status.classList.toggle('hidden',conciseEncrypted&&!vm.stale); }
      var times = [];
      if (validDate(o.read_at)) times.push(tr('bindex.overviewRead', {time: date(o.read_at)}));
      if (validDate(l.read_at)) times.push(tr('bindex.listRead', {time: date(l.read_at)}));
      set(id, 'bkReadAt', times.length ? times.join(' · ') : (vm.scenario === 'empty' ? '' : tr('bindex.notRead')));
      var detail = node(id, 'bkReadDetail');
      if (detail) {
        var messages = [];
        if (vm.stale&&!conciseEncrypted) messages.push(tr('bindex.previousRead'));
        if (options.message && o.message_code && o.status !== 'missing') {
          var overviewMessage=o.plist_file&&o.plist_limit_mib?tr('check.plistLimit',{file:o.plist_file,limit:o.plist_limit_mib}):options.message({message_code:o.message_code},'common.operationFailed');
          messages.push(tr('bindex.overviewDetail',{message:overviewMessage}));
        }
        if (vm.scenario === 'encryptedFailed' && options.message) {
          messages.push(options.message({message_code: l.message_code || data.refresh.message_code}, 'common.operationFailed'));
        } else if (options.message && l.message_code && l.status !== 'missing'&&!(conciseEncrypted&&l.message_code==='api.backup_index_encrypted')) messages.push(tr('bindex.listDetail', {message: options.message({message_code: l.message_code}, 'common.operationFailed')}));
        detail.textContent = messages.join(' '); detail.classList.toggle('hidden', !messages.length);
      }
      var refresh = node(id, 'bkRefresh'); if (refresh) refresh.disabled = vm.busy;
      set(id, 'bkRefreshLabel', tr(vm.busy ? 'bindex.refreshing' : ['failed', 'firstFailed', 'unavailable'].indexOf(vm.scenario) >= 0 ? 'bindex.retry' : 'bmgmt.infoRefresh'));
      var csv = node(id, 'bkCSV'), url = csvURL(id, data);
      if (csv) { if (url) csv.setAttribute('href', url); else csv.removeAttribute('href'); csv.setAttribute('aria-disabled', String(!url)); csv.setAttribute('tabindex', url ? '0' : '-1'); csv.setAttribute('title', tr(url ? 'bindex.fullCSV' : 'bindex.noCSV')); }
      var search = node(id, 'bkSearch'); if (search) { search.disabled = l.status !== 'available'; if (search.value !== state.query) search.value = state.query || ''; }
      set(id, 'bkPreview', l.status === 'available' ? tr('bindex.preview', {loaded: number(vm.loaded), total: vm.count === null ? '—' : number(vm.count)}) : '');
      var box = node(id, 'list'); if (box) {
        box.replaceChildren(); box.setAttribute('aria-busy', String(vm.busy && !vm.rows.length));
        if (vm.rows.length) {
          vm.rows.forEach(function (entry) {
            if (!entry.fields) {
              fileRow(box, entry.domain || '', entry.relative_path || entry.file_id || '—');
              return;
            }
            var row = doc.createElement('div');
            row.className = 'backup-file-row backup-file-path';
            row.textContent = entry.fields.join(',  ');
            box.appendChild(row);
          });
        } else {
          var empty = doc.createElement('div'); empty.className = 'backup-list-empty';
          empty.textContent = tr(l.status === 'available' ? (vm.loaded ? 'bindex.noMatches' : 'bindex.emptyManifest') : vm.scenario === 'first' ? 'bindex.readingList' : vm.scenario === 'encrypted' ? 'bindex.encryptedList' : vm.scenario === 'empty' ? 'bmgmt.noBackup' : 'bindex.noList'); box.appendChild(empty);
        }
      }
      set(id, 'listPage', l.status === 'available' ? (vm.page + 1) + ' / ' + vm.pages : '—');
      set(id, 'listMeta', l.status === 'available' ? tr(state.query ? 'bindex.matches' : 'bindex.range', {start: number(vm.matches ? vm.page * PAGE_SIZE + 1 : 0), end: number(Math.min((vm.page + 1) * PAGE_SIZE, vm.matches)), n: number(vm.matches)}) : '');
      var prev = node(id, 'bkPrev'), next = node(id, 'bkNext'); if (prev) prev.disabled = !vm.matches || vm.page === 0; if (next) next.disabled = !vm.matches || vm.page === vm.pages - 1;
    };
  }
  return {create: create, classify: classify, view: view, csvURL: csvURL, validDate: validDate, domRenderer: domRenderer};
});
