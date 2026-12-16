// Isolated world: passes the page's request to the background, which takes
// the origin from the sender, never from the page.
window.addEventListener('message', async (e) => {
  if (e.source !== window || typeof e.data !== 'string' || !e.data.startsWith('talaria-passkey:')) return;
  const req = JSON.parse(e.data.slice('talaria-passkey:'.length));
  let reply;
  try { reply = await browser.runtime.sendMessage({ type: 'passkey_ceremony', op: req.op, opts: req.opts }); }
  catch (err) { reply = { error: String(err) }; }
  window.postMessage('talaria-passkey-reply:' + JSON.stringify(Object.assign({ id: req.id }, reply)), window.location.origin);
});
