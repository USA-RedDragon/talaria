// The passkey windows: unlock, enrollment, the check-listed step, backups and
// sync, drawn exactly as the approved mockup. Each window answers its flow
// through the background (runtime.sendMessage); nothing here holds keys.
'use strict';
(() => {
  const $ = () => document.getElementById('app');
  const key = '<svg aria-hidden="true" viewBox="0 0 24 24"><circle cx="8" cy="8" r="5"/><path d="M12 12l9 9m-3-3 3-3m-6 0 3-3"/></svg>';
  const BRAND = 'Talaria for Firefox';
  const send = (cmd, extra) => {
    window.__lastCmd = cmd;
    return browser.runtime.sendMessage(Object.assign({ type: 'passkey_ui', cmd }, extra || {}));
  };
  window.addEventListener('error', (e) => { window.__uiError = String(e.message); });
  window.addEventListener('unhandledrejection', (e) => { window.__uiReject = String(e.reason); });
  const params = new URLSearchParams(location.search);
  const view = (location.hash || '#unlock').slice(1);
  const data = params.get('d') ? JSON.parse(decodeURIComponent(params.get('d'))) : {};
  // The flow id lets the background match this window's answer to its waiter.
  const flow = params.get('flow') || null;

  // The mockup's own panel titles: the first-run and unlock windows say
  // Talaria for Firefox, the Backups, Sync and Delete windows name theirs
  // and run the full width of a wide window.
  const BRANDS = { backups: 'Passkey backups', export: 'Passkey backups', import: 'Passkey backups',
    sync: 'Passkey sync', delete: 'Passkeys on this computer' };
  const WIDE = new Set(['backups', 'delete', 'sync']);
  // Markup is built only through h: every interpolated value is HTML-escaped
  // unless it is already Raw (markup this file wrote itself, or the output of
  // another h call). rp.name, the account, the origin and the rpId come from
  // the website, so none of them may reach innerHTML unescaped.
  class Raw { constructor(s) { this.s = s; } toString() { return this.s; } }
  const raw = (s) => new Raw(s);
  const esc = (v) => String(v === undefined || v === null ? '' : v)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  const part = (v) => (v instanceof Raw ? v.s : Array.isArray(v) ? v.map(part).join('') : esc(v));
  const h = (strs, ...vals) => raw(strs.reduce((out, s, i) => out + s + (i < vals.length ? part(vals[i]) : ''), ''));
  const el = (html, brand) => {
    if (!(html instanceof Raw)) { throw new Error('el needs markup built with h'); }
    const root = document.createElement('div');
    root.className = 'window' + (WIDE.has(view) ? ' wide' : '');
    root.innerHTML = h`<div class="brand">${raw(key)}${brand || BRANDS[view] || BRAND}</div>${html}`.s;
    return root;
  };
  const siteName = () => data.rpName || data.rpId || '';
  // siteRows are the Site and Account rows the mockup's Backups, Sync and
  // Delete windows start with.
  const siteRows = () => [['Site', data.origin || data.rpId || '—']].concat(data.account ? [['Account', data.account]] : []);
  // ago words a sync time (ms) the way the mockup does: just now, minutes
  // ago, then the day and time.
  const clock = (d) => d.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' }).replace(/\u202f/g, ' ');
  const ago = (t) => {
    const min = Math.floor((Date.now() - t) / 60000);
    if (min < 1) { return 'Synced just now'; }
    if (min < 60) { return `Synced ${min} minute${min === 1 ? '' : 's'} ago`; }
    const d = new Date(t);
    const day = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
    const back = Math.round((day(new Date()) - day(d)) / 86400000);
    if (back === 0) { return 'Last sync today ' + clock(d); }
    if (back === 1) { return 'Last sync yesterday ' + clock(d); }
    return 'Last sync ' + d.toLocaleDateString('en-US', { month: 'short', day: 'numeric' }) + ' ' + clock(d);
  };
  // computerRows is the Which-computers list: This computer first, then the
  // others newest first. The names come from the hub, so they are escaped
  // like every other value; with no list from the hub only this computer
  // shows.
  const computerRows = (meta) => {
    const list = Array.isArray(meta.computers) ? meta.computers : [];
    const mine = list.find((c) => c && c.this);
    const when = mine ? mine.synced_at * 1000 : meta.last_sync;
    const rows = [['This computer', when ? ago(when) : 'Not synced yet']];
    list.filter((c) => c && !c.this).sort((x, y) => y.synced_at - x.synced_at)
      .forEach((c) => rows.push([c.name || 'Another computer', ago(c.synced_at * 1000)]));
    return rows.map(([name, t]) => h`<div class="event"><strong>${name}</strong><small>${t}</small></div>`);
  };
  // fields, btn and row take plain strings and escape them; pass a Raw only
  // for markup this file wrote.
  const fields = (rows) => h`<dl>${rows.map(([k, v]) => h`<dt>${k}</dt><dd>${v}</dd>`)}</dl>`;
  const btn = (label, act, cls = '', small = '') =>
    h`<button data-act="${act}" class="${cls}">${label}${small ? h`<small>${small}</small>` : ''}</button>`;
  const row = (...b) => h`<div class="row">${b.filter(Boolean)}</div>`;
  const pass = (label, id) => h`<div>${label}</div><input class="field" type="password" id="${id}" aria-label="${label}" autocomplete="new-password">`;
  const act = async (a, answer) => {
    if (flow) { await send('answer', { flow, answer }); }
    await send('close', { view });
  };

  const views = {
    unlock(st) {
      if (st && st.has_store) {
        return el(h`<h2>Unlock your passkeys</h2><p>Enter your Talaria passphrase on this computer. Closing Firefox locks your passkeys again.</p>
          ${pass('Passphrase', 'pw')}
          <p class="sub">Scheduled jobs can’t use locked passkeys.</p>
          ${row(btn('Keep locked', 'cancel', ''), btn('Unlock for this Firefox session', 'unlock', 'primary'))}`);
      }
      return el(h`<h2>Set a passphrase for your passkeys</h2><p>Talaria stores your passkeys encrypted on this computer and syncs them through your hub. Choose the passphrase that unlocks them on every computer.</p>
        ${pass('New passphrase', 'pw')}${pass('Repeat passphrase', 'pw2')}
        <p class="note">Talaria can’t recover this passphrase. Keep a backup of your passkeys on the sites.</p>
        ${row(btn('Cancel', 'cancel', ''), btn('Set passphrase', 'unlock', 'primary'))}`);
    },

    enroll(st) {
      const account = data.account ? h`${data.account} <small>Unverified · supplied by the site</small>` : '—';
      const rp = h`${data.rpId}${data.rpName ? h`<small>${data.rpName} · name supplied by the site</small>` : ''}`;
      return el(h`<h2>Save a passkey for ${data.rpName || data.rpId}?</h2>
        ${fields([['Site', data.origin], ['Relying party', rp],
          ['Account', account], ['Save in', 'Encrypted on this computer · unlock each Firefox session']])}
        <p>This doesn’t give chats or scheduled jobs permission to sign in.</p>
        ${row(btn('Cancel', 'cancel', ''), btn('Save passkey', 'save', 'primary'))}`);
    },

    confirm(st) {
      return el(h`<h2>Check your passkey list on ${siteName()}</h2>
        <p>Talaria hasn’t received confirmation yet. This passkey can’t be used until you confirm it appears on the site.</p>
        ${row(btn('Check later', 'cancel', ''), btn('It’s listed', 'listed', 'primary'))}`);
    },

    backups(st) {
      const last = st && st.meta && st.meta.last_backup ? 'Last backed up: ' + new Date(st.meta.last_backup).toLocaleString() :
        raw('<strong class="warn">Not backed up</strong>');
      return el(h`<h2>${siteName() || 'Passkey backups'}</h2>
        ${fields(siteRows().concat([['Backup', last]]))}
        <p>Save an encrypted file somewhere safe. You’ll need both the file and its passphrase to restore your passkey.</p>
        ${row(btn('Export to file', 'export', 'primary'), btn('Restore from file', 'import'))}`);
    },

    export(st) {
      return el(h`<h2>Export encrypted backup</h2><p>${siteName() || 'All passkeys'}${data.account ? ' · ' + data.account : ''}</p>
        ${pass('New backup passphrase', 'pw')}${pass('Repeat backup passphrase', 'pw2')}
        <p>Talaria can’t recover this passphrase. Store it separately from the file.</p>
        ${row(btn('Cancel', 'cancel', ''), btn('Choose where to save', 'saved', 'primary'))}`);
    },

    import(st, wrong) {
      return el(h`<h2>Restore a passkey</h2><p>Restoring a key won’t restore permission to use it.</p>
        ${btn('Choose encrypted file', 'picked')}
        ${wrong ? raw('<p class="warn">Couldn’t unlock the file. Check your passphrase and file. Nothing was restored.</p>') : ''}
        ${pass('Backup passphrase', 'pw')}
        ${row(btn('Cancel', 'cancel', ''), btn('Restore', 'restore', 'primary'))}`);
    },

    delete() {
      const account = data.account ? [['Account', data.account]] : [];
      return el(h`<h2>Delete this passkey?</h2>
        ${fields([['Site', data.origin || data.rpId], ...account])}
        <p>This removes the key and its permissions from this computer. It won’t remove the entry on ${siteName()} or erase backup files. Make sure you have another way to sign in.</p>
        <p>Existing site sessions stay signed in.</p>
        ${row(btn('Cancel', 'cancel', ''), btn('Delete passkey', 'deleted', 'danger'))}`);
    },

    sync(st, confirmOff) {
      const meta = (st && st.meta) || {};
      if (meta.synced === false) {
        return el(h`<h2>Sync passkeys through your hub?</h2>
          <p>Every Talaria extension on your computers gets your passkeys when you unlock it there. The hub stores the vault encrypted; it never sees your passphrase.</p>
          ${row(btn('Cancel', 'close', ''), btn('Turn on sync', 'syncon', 'primary'))}`);
      }
      if (confirmOff) {
        return el(h`<h2>Turn off sync?</h2>
          ${fields(siteRows())}
          <p>Your other computers stop getting this passkey. Passkeys already on them stay.</p>
          ${row(btn('Cancel', 'syncback', ''), btn('Turn off sync', 'syncyes', 'danger'))}`);
      }
      const last = meta.last_sync ? new Date(meta.last_sync).toLocaleString() : 'never';
      return el(h`<h2>${siteName() || 'Passkey sync'}</h2>
        ${fields(siteRows().concat([['Sync', 'Synced through your hub'], ['Last sync', last]]))}
        <p>Which computers have it:</p>
        ${computerRows(meta)}
        ${row(btn('Sync now', 'syncnow', 'primary'), btn('Turn off sync', 'syncoff', 'danger'))}`);
    },
  };

  async function draw(inner, st) {
    document.title = 'Talaria · ' + view;
    const app = $();
    app.replaceChildren(inner(st));
    app.classList.toggle('wide', WIDE.has(view));
    return st;
  }

  function read(file) {
    return new Promise((resolve) => {
      const r = new FileReader();
      r.onload = () => resolve(String(r.result));
      r.readAsText(file);
    });
  }

  // download saves the backup through the page's own link, so the extension
  // needs no downloads permission; Firefox asks where to save it.
  function download(name, text) {
    const url = URL.createObjectURL(new Blob([text], { type: 'application/json' }));
    const a = document.createElement('a');
    a.href = url;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
  }

  document.addEventListener('click', async (e) => {
    const a = e.target.closest('button') && e.target.closest('button').dataset.act;
    if (!a) { return; }
    const app = $();
    const val = (id) => (document.getElementById(id) || {}).value || '';
    switch (a) {
    case 'cancel': case 'close': act(a, a === 'cancel' ? null : a); window.close(); return;
    case 'unlock': {
      const out = await send('unlock', { passphrase: val('pw') });
      if (out && out.ok) { act('unlock', 'unlocked'); return; }
      const wrong = document.createElement('p');
      wrong.className = 'warn';
      wrong.textContent = 'That passphrase did not unlock your passkeys.';
      app.appendChild(wrong);
      return;
    }
    case 'save': act('save', 'save'); return;
    case 'deleted': {
      const out = await send('delete', { rp_id: data.rpId });
      if (out && out.ok) { act('deleted', 'deleted'); window.close(); }
      return;
    }
    case 'listed': await send('confirm', { credential: data.credential }); act('listed', 'listed'); return;
    case 'export': await send('state').then(async (st) => draw(views.export, st)); return;
    case 'import': await send('state').then(async (st) => draw(views.import, st)); return;
    case 'picked': {
      const picker = document.createElement('input');
      picker.type = 'file';
      picker.accept = 'application/json,.json';
      picker.onchange = async () => {
        if (picker.files[0]) { window.__passkeyBlob = await read(picker.files[0]); }
      };
      picker.click();
      return;
    }
    case 'saved': {
      if (val('pw') !== val('pw2')) { return; }
      const out = await send('export', { passphrase: val('pw') });
      if (out && out.blob) { await download('talaria-passkeys.json', JSON.stringify(out.blob, null, 2)); }
      send('state').then((st) => draw(views.backups, st));
      return;
    }
    case 'restore': {
      const blob = window.__passkeyBlob;
      if (!blob) { return; }
      const out = await send('restore', { blob, passphrase: val('pw') });
      if (out && out.ok) { send('state').then((st) => draw(views.backups, st)); return; }
      send('state').then((st) => draw((s) => views.import(s, true), st));
      return;
    }
    case 'syncnow': {
      const out = await send('sync');
      const st = await send('state');
      if (out && !out.ok) { draw(views.sync, st); return; }
      draw(views.sync, st);
      return;
    }
    case 'syncoff': { const st = await send('state'); draw((x) => views.sync(x, true), st); return; }
    case 'syncback': { const st = await send('state'); draw(views.sync, st); return; }
    case 'syncon': case 'syncyes': {
      await send(a === 'syncon' ? 'syncon' : 'syncoff');
      send('state').then((st) => draw(views.sync, st));
      return;
    }
    default:
    }
  });

  send('state').then((st) => draw(views[view] || views.unlock, st)).catch(() => draw(views[view] || views.unlock, null));
})();
