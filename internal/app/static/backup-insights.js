(function (global) {
  'use strict';
  const doc = global.document;
  const tr = (key, params) => global.IOSBKI18n.t(key, params);
  const t = (key, params) => tr('insights.' + key, params);
  const date = value => global.IOSBKI18n.formatDate(value);
  const bytes = value => value == null || value < 0 ? '—' : global.formatBackupBytes(value);
  const rate = value => bytes(Math.round(value)) + '/s';
  const elapsed = ms => {
    const s = Math.round(ms / 1000);
    return [Math.floor(s / 3600), Math.floor(s / 60) % 60, s % 60].map(n => String(n).padStart(2,'0')).join(':');
  };
  function node(tag, text, cls) {
    const n = doc.createElement(tag);
    if (text != null) n.textContent = text;
    if (cls) n.className = cls;
    return n;
  }
  function button(text, action) {
    const b = node('button', text, 'history-button');
    b.type = 'button'; b.onclick = action;
    return b;
  }
  function note(host, text, warn) {
    host.append(node('p', text, warn ? 'history-warning' : 'history-note'));
  }
  function metrics(host, pairs) {
    const grid = node('dl', null, 'insight-grid');
    for (const [label, value] of pairs) {
      const cell = node('div');
      cell.append(node('dt', label), node('dd', value));
      grid.append(cell);
    }
    host.append(grid);
  }
  function chart(host, title, values, labels) {
    if (!values.length) return;
    const peak = Math.max(1,...values), plot = node('div', null, 'insight-plot');
    plot.setAttribute('role','img'); plot.setAttribute('aria-label', title);
    values.forEach((v,i) => {
      const bar = node('span');
      bar.style.height = (100 * v / peak) + '%'; bar.title = labels[i];
      plot.append(bar);
    });
    note(host,title); host.append(plot);
  }
  const avg = p => p.metered && p.device_ms > 0 ? p.received * 1000 / p.device_ms : null;
  function copyMetrics(host,p) {
    const rows=[[t('cloned'),bytes(p.cloned_bytes)],[t('copied'),bytes(p.copied_bytes)]];
    if (p.reused_bytes) rows.push([t('reused'),bytes(p.reused_bytes)]);
    metrics(host,rows);
  }
  function report(host, job, previous) {
    if (!host) return;
    host.replaceChildren();
    if (!job || !job.performance) return;
    const p = job.performance, phases = p.phases_ms || {}, speed = avg(p);
    const mode = key => tr('jobs.mode.' + (key || 'unknown'));
    host.append(node('strong', t('report') + ' · ' + elapsed(p.total_ms)));
    note(host,[tr('jobs.source.' + job.source),p.connection,tr('history.encryption.' + (p.encryption || 'unknown')),tr('jobs.state.' + job.state)].join(' · '));
    note(host,t('modes',{requested:mode(job.requested_mode),effective:mode(p.effective),observed:mode(job.observed_mode)}));
    if (p.metered) {
      metrics(host,[[t('rx'),bytes(p.received)],[t('tx'),bytes(p.sent)],[t('average'),speed == null ? '—' : rate(speed)],[t('peak'),rate(p.peak_10s_bytes/10)],[t('messages'),p.messages]]);
      const samples = (p.samples || []).map(n => n/p.bucket_seconds);
      chart(host,t('speed',{seconds:p.bucket_seconds}),samples,samples.map((v,i) => elapsed(i*p.bucket_seconds*1000)+' · '+rate(v)));
    } else note(host,t('noMeter'));
    function breakdown(container, parts, total) {
      const other=total-parts.reduce((n,x)=>n+(x[1]||0),0);
      if (other>0) parts.push([t('other'),other]);
      const bar=node('div',null,'insight-time');
      bar.setAttribute('aria-hidden','true');
      for (const [key,ms] of parts) {
        if (!ms) continue;
        const part=node('span');part.style.flexGrow=String(ms);part.title=key+' · '+elapsed(ms);
        bar.append(part);
      }
      container.append(bar);
      metrics(container,parts.filter(x=>x[1]>0).map(([k,v])=>[k,elapsed(v)]));
    }
    breakdown(host,[[t('prepare'),p.prepare_ms],[t('device'),p.device_ms],
      [tr('check.title'),p.check_ms],[t('commit'),p.history_ms]],p.total_ms);
    if (p.cloned_bytes || p.copied_bytes || p.reused_bytes) copyMetrics(host,p);
    if (p.device_ms>0 && Object.keys(phases).length) {
      const details=node('details');
      details.append(node('summary',t('timing',{share:Math.round(100*p.device_ms/p.total_ms)})));
      breakdown(details,[[t('protocol'),phases.waiting_device], [t('receive'),phases.receiving],
      [tr('jobs.phase.sending'),phases.sending], [tr('jobs.phase.waiting_authorization'),phases.waiting_authorization],
      [tr('jobs.phase.preparing'),phases.preparing]],p.device_ms);
      host.append(details);
    }
    if (p.effective==='full' && job.requested_mode==='auto') note(host,t('baseline'));
    if (phases.waiting_device > p.device_ms/2) note(host,t('waiting'));
    if (p.copied_bytes && p.prepare_ms > p.total_ms/4) note(host,t('slowCopy'));
    if (previous && speed!=null && speed < avg(previous)*0.7) note(host,t('slower'));
  }
  function performancePanel(host, jobs) {
    if (!jobs.length) { note(host,t('noReport')); return; }
    const trend = jobs.slice().reverse();
    chart(host,t('trend'),trend.map(j=>j.performance.total_ms),trend.map(j=>date(j.started_at)+' · '+elapsed(j.performance.total_ms)));
    const picker = node('select',null,'iosbk-in'), detail = node('div',null,'insight-report');
    picker.setAttribute('aria-label',t('report'));
    jobs.forEach((j,i) => {
      const opt = node('option',date(j.started_at)+' · '+elapsed(j.performance.total_ms)+' · '+tr('jobs.state.'+j.state));
      opt.value=String(i); picker.append(opt);
    });
    picker.onchange=()=>{
      const idx=Number(picker.value), j=jobs[idx];
      const prev=j.observed_mode!=='unknown' && j.performance.encryption && jobs.slice(idx+1).find(o=>o.state==='succeeded' && o.performance.connection===j.performance.connection &&
        o.observed_mode===j.observed_mode && o.performance.encryption===j.performance.encryption && avg(o.performance)>0);
      report(detail,j,prev && j.state==='succeeded' && prev.performance);
    };
    host.append(picker,detail); picker.value='0'; picker.onchange();
  }
  function storagePanel(host, view, jobs) {
    const d=view.data, storage=d.storage || {}, source=d.current_source || {};
    const current=view.points.find(p=>p.id===source.point_id);
    const size=current && current.bytes_known ? current.bytes : d.current_bytes_known ? d.current_bytes : null;
    const free=storage.state==='available'?storage.available_bytes:null, total=storage.total_bytes;
    metrics(host,[[t('current'),bytes(size)],[t('logical'),bytes(d.logical_bytes)+(d.bytes_known?'':' *')],[t('free'),bytes(free)],[t('volume'),bytes(total)],[t('exclusive'),tr('history.unknown')]]);
    if (!d.bytes_known) note(host,'* '+tr('history.sizePartial'));
    if (total && free!=null) {
      const meter=node('meter'); meter.min=0; meter.max=total; meter.value=total-free;
      meter.setAttribute('aria-label',t('used')); host.append(meter);
      if (free<total/10) note(host,t('low'),true);
    }
    const last=jobs.find(j=>j.performance.cloned_bytes || j.performance.copied_bytes || j.performance.reused_bytes);
    if (last) {
      note(host,t('lastCopy',{time:date(last.started_at)}));
      copyMetrics(host,last.performance);
    }
    if (d.policy.enabled && source.available && size!=null) note(host,t('reserve',{size:bytes(size)}),free!=null && free<size);
    note(host,t('shared'));
    const edit=button(tr('history.policyTitle'));
    edit.dataset.consoleAction='settings'; edit.dataset.udid=view.udid; edit.dataset.group='history';
    host.append(edit);
  }
  function table(host,headers,rows) {
    if (!rows.length) return;
    const wrap=node('div',null,'insight-scroll'), tbl=node('table');
    const top=node('tr'); headers.forEach(h=>top.append(node('th',h))); tbl.append(top);
    for (const row of rows) {
      const line=node('tr'); row.forEach(x=>line.append(node('td',x))); tbl.append(line);
    }
    wrap.append(tbl);host.append(wrap);
  }
  const delta = d => d.partial ? '—' : (d.after>d.before?'+':d.after<d.before?'−':'') + bytes(Math.abs(d.after-d.before));
  function showDiff(host, data) {
    const kinds=['added','removed','changed','unknown','unchanged'];
    metrics(host,kinds.map(k=>[t(k),data[k]]).concat([[t('delta'),delta(data)]]));
    if (data.partial) note(host,tr('history.sizePartial'));
    for (const group of ['categories','apps']) {
      const rows=Object.entries(data[group]).sort((a,b)=>Math.abs(b[1].after-b[1].before)-Math.abs(a[1].after-a[1].before));
      table(host,[t(group),...kinds.map(k=>t(k)),t('before'),t('after'),t('delta')],rows.map(([k,v])=>[
        group==='categories'?tr('bindex.category.'+k):k,...kinds.map(key=>v[key]),bytes(v.before)+(v.partial?' *':''),bytes(v.after)+(v.partial?' *':''),delta(v)]));
    }
    if (data.truncated) note(host,t('limited'));
    if (data.files && data.files.length) {
      const details=node('details'); details.append(node('summary',t('paths')));
      table(details,[t('paths'),t('kind'),t('before'),t('after')],data.files.map(f=>[f.domain+'/'+f.path,t(f.kind),f.kind==='added'?'—':bytes(f.before),f.kind==='removed'?'—':bytes(f.after)]));
      host.append(details);
    }
  }
  function compatible(a,b) {
    return a.id!==b.id && a.state==='normal' && b.state==='normal' && a.encryption!=='unknown' &&
      a.encryption===b.encryption && a.generation_id && a.generation_id===b.generation_id;
  }
  function diffPanel(host,points,request,url,signal) {
    const seen=new Map(), pairs=[];
    for (let i=points.length-1;i>=0;i--) {
      const p=points[i];
      if (p.state!=='normal') continue;
      const older=seen.get(p.generation_id);
      if (older && compatible(p,older)) pairs.push(p);
      seen.set(p.generation_id,p);
    }
    pairs.reverse();
    if (!pairs.length) { note(host,t('needTwo')); return; }
    const row=node('div',null,'insight-actions'), result=node('div');
    const to=node('select',null,'iosbk-in'), from=node('select',null,'iosbk-in');
    const verify=node('input'), label=node('label');verify.type='checkbox';label.append(verify,node('span',t('verify')));
    const run=button(t('compare'),compare), stop=button(tr('history.cancel'),()=>active.abort());
    let active;
    function fill(select,items,key) {
      select.replaceChildren(); select.setAttribute('aria-label',t(key));
      for (const item of items) {
        const opt=node('option',date(item.completion_unknown?item.committed_at:item.completed_at)+' · '+item.id.slice(0,6));
        opt.value=item.id;select.append(opt);
      }
      select.value=items[0].id;
    }
    function change() {
      const p=points.find(p=>p.id===to.value);
      fill(from,points.slice(points.indexOf(p)+1).filter(o=>compatible(p,o)),'before');
      verify.checked=false;label.hidden=p.encryption!=='unencrypted';result.replaceChildren();
    }
    async function compare() {
      if (active) return;
      active=new AbortController(); const abort=()=>active.abort();
      signal.addEventListener('abort',abort);
      run.disabled=verify.disabled=from.disabled=to.disabled=true;stop.hidden=false;
      result.replaceChildren();note(result,t('scanning'));
      try {
        const data=await request(url,active.signal,'POST',{from:from.value,to:to.value,verify:verify.checked});
        if (!active.signal.aborted) {result.replaceChildren();showDiff(result,data);}
      } catch (e) {result.replaceChildren();note(result,e.name==='AbortError'?t('cancelled'):e.message);}
      finally {
        signal.removeEventListener('abort',abort); active=null;
        run.disabled=verify.disabled=from.disabled=to.disabled=false;stop.hidden=true;
      }
    }
    fill(to,pairs,'after'); change(); to.onchange=change; from.onchange=verify.onchange=()=>result.replaceChildren();
    result.setAttribute('aria-live','polite');
    row.append(from,node('span','→'),to,label,run,stop);
    host.append(row);note(host,t('scope'));host.append(result);
    compare();
  }
  let current;
  function close(u) {
    if (!current || current.u!==u) return;
    current.abort?.abort(); current.root.ontoggle=null;
    current.root.lastElementChild.replaceChildren();current=null;
  }
  function update(view,request) {
    const u=view.udid, root=doc.getElementById('insights-'+u);
    if (!root) return;
    const key=JSON.stringify([u,global.IOSBKI18n.getLocale(),view.data.total,view.points.map(p=>[p.id,p.state,p.generation_id]),view.data.busy,view.data.current_bytes_state,view.data.policy]);
    if (current && current.key===key) {current.view=view;return;}
    const tab=current?.u===u?current.tab:'report';
    if (current) close(current.u);
    const state=current={u,root,key,view,tab};
    const body=root.lastElementChild, nav=node('div',null,'insight-actions'), panel=node('div');
    const tabs=['report','space','diff'];
    for (const k of tabs) nav.append(button(t(k),()=>load(k)));
    body.append(nav,panel);
    const url='/api/backup-history/'+encodeURIComponent(u);
    async function load(k) {
      state.abort?.abort();state.tab=k;
      const signal=(state.abort=new AbortController()).signal;
      tabs.forEach((key,i)=>nav.children[i].setAttribute('aria-pressed',String(key===k)));
      panel.replaceChildren();
      if (!root.open) return;
      note(panel,tr('history.loading'));
      try {
        if (k==='diff') {
          if (state.view.data.busy) {panel.replaceChildren();note(panel,tr('history.busy'));return;}
          let points=state.view.points.slice(), offset=state.view.data.next_offset;
          while (offset) {
            const page=await request(url+'?offset='+offset,signal);
            points=points.concat(page.points);offset=page.next_offset;
          }
          if (signal.aborted) return;
          panel.replaceChildren();
          diffPanel(panel,Array.from(new Map(points.map(p=>[p.id,p])).values()),request,url+'/diff',signal);
        } else {
          const jobs=await request(url+'/performance',signal);
          if (signal.aborted) return;
          panel.replaceChildren();
          if (k==='report') performancePanel(panel,jobs); else storagePanel(panel,state.view,jobs);
        }
      } catch(e) {if (!signal.aborted) {panel.replaceChildren();note(panel,e.message,true);}}
    }
    root.ontoggle=()=>load(state.tab);if (root.open) load(tab);
  }
  global.IOSBKInsights={update,close,report,compatible,delta};
})(window);
