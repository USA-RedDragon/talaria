// The passkey view of the toolbar popup (pagechat.html): the list of the
// passkeys on this computer, with the buttons that open the extension's own
// Backups, Sync, Delete and Restore windows, and Lock now. It holds no key
// and decides nothing: it asks the background (passkey_ui) for metadata and
// asks it to open a window, where every passphrase and every decision stay.
// Every value comes from the site, so it only ever reaches textContent.
'use strict';
globalThis.PKPopup = (() => {
  const el = (tag, cls, text, ...kids) => {
    const n = document.createElement(tag);
    if (cls) { n.className = cls; }
    if (text) { n.textContent = text; }
    n.append(...kids);
    return n;
  };
  const clock = (d) => d.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' }).replace(/\u202f/g, ' ');
  const when = (sec) => new Date(sec * 1000).toLocaleString('en-US', { month: 'short', day: 'numeric', year: 'numeric',
    hour: 'numeric', minute: '2-digit' }).replace(/\u202f/g, ' ');
  // ago words a sync time the way the Sync window does.
  const ago = (sec) => {
    const t = sec * 1000;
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

  // create draws into root. send(cmd, extra) is the passkey_ui message to the
  // background.
  function create({ root, send }) {
    let note = '';

    const button = (label, cls, onclick) => {
      const b = el('button', cls, label);
      b.type = 'button';
      b.addEventListener('click', onclick);
      return b;
    };

    // open asks the background to open one of the extension's windows.
    const open = (msg) => async () => {
      let out;
      try { out = await send('window', msg); } catch (e) { out = { error: String(e) }; }
      if (out && out.error) {
        note = 'Couldn’t open that window.';
      } else if (msg.view === 'unlock') {
        note = '';
      }
      await load();
    };

    const card = (c) => {
      const name = c.rp_name || c.rp_id;
      let sync = ['Not synced'];
      if (c.sync === 'synced') { sync = ['Synced through your hub', el('small', '', ago(c.last_sync))]; }
      if (c.sync === 'pending') { sync = ['Synced through your hub', el('small', '', 'Changes not synced yet')]; }
      if (c.sync === 'none') { sync = ['Synced through your hub', el('small', '', 'Not synced yet')]; }
      const who = { rp_id: c.rp_id, account: c.account };
      const sec = el('section', 'window', '',
        el('div', 'site', '', el('h3', '', name), el('small', '', c.rp_id + ' · name supplied by the site')),
        el('dl', '', '',
          el('dt', '', 'Account'), el('dd', '', c.account, el('small', '', 'Unverified · supplied by the site')),
          el('dt', '', 'Backup'), el('dd', '', '', c.last_backup ? 'Last backed up: ' + when(c.last_backup) :
            el('strong', 'warn', 'Not backed up')),
          el('dt', '', 'Sync'), el('dd', '', '', ...sync)),
        el('div', 'row', '',
          button('Backups', '', open(Object.assign({ view: 'backups' }, who))),
          button('Sync', '', open(Object.assign({ view: 'sync' }, who))),
          button('Delete passkey', 'danger', open(Object.assign({ view: 'delete' }, who)))));
      sec.setAttribute('aria-label', name);
      return sec;
    };

    const panel = (title, ...rest) => el('section', 'window', '', el('h2', '', title), ...rest);
    const warn = () => (note ? [el('p', 'warn', note)] : []);

    function show(st) {
      const scroll = el('div', 'scroll');
      let foot = null;
      if (st.locked) {
        scroll.append(...warn(), panel('Passkeys locked',
          el('p', '', 'Enter your Talaria passphrase on this computer. Closing Firefox locks your passkeys again.'),
          el('p', 'sub', 'Scheduled jobs can’t use locked passkeys.'),
          el('div', 'row', '', button('Unlock passkeys', 'primary', open({ view: 'unlock' })))));
      } else if (!st.creds.length) {
        scroll.append(...warn(), panel('No passkeys on this computer',
          el('p', '', 'Restoring a key won’t restore permission to use it.'),
          el('div', 'row', '', button('Restore from file', 'primary', open({ view: 'import' })))));
      } else {
        scroll.append(...warn(), ...st.creds.map(card));
        foot = el('div', 'foot', '', el('div', 'row', '',
          button('Restore from file', '', open({ view: 'import' })),
          button('Lock now', '', async () => { await send('lock'); note = ''; await load(); })));
      }
      root.replaceChildren(...[scroll, foot].filter(Boolean));
    }

    async function load() {
      let st;
      try {
        st = await send('list');
        if (!st || st.error) { throw new Error('list refused'); }
      } catch (e) {
        const scroll = el('div', 'scroll', '', panel('Couldn’t read your passkeys',
          el('p', '', 'Talaria’s passkey store didn’t answer.'),
          el('div', 'row', '', button('Try again', '', () => load()))));
        root.replaceChildren(scroll);
        return;
      }
      st.creds = Array.isArray(st.creds) ? st.creds : [];
      show(st);
    }

    return { load };
  }

  return { create };
})();
