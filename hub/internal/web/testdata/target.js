"use strict";
// Shared by CDP and BiDi. Resolve the selector again on every frame: a
// snapshot can replace the node between two attempts. Do not replay actions.
module.exports = (ev) => {
  async function run(selector, action, {timeout = Number(process.env.CDP_TIMEOUT_MS) || 30000, min = 1, enabled, within, label} = {}) {
    const end = Date.now() + timeout;
    for (;;) {
      const result = await ev(`(() => {
        const nodes = [...document.querySelectorAll(${JSON.stringify(selector)})]
          .filter(n => ${label ? `n.textContent.trim() === ${JSON.stringify(label)}` : 'true'});
        const all = ${action === "texts"};
        if (nodes.length < ${min}) return {state: 'detached (' + nodes.length + ' found)'};
        const first = nodes.find(n => n.checkVisibility({visibilityProperty:true, opacityProperty:true})) || nodes[0];
        const children = ${within ? `Array.from(first.querySelectorAll(${JSON.stringify(within)}))` : 'nodes'};
        const checks = all ? children : [first];
        const control = ${enabled ? `document.querySelector(${JSON.stringify(enabled)})` : 'first'};
        for (const n of checks.concat(control)) {
          if (!n?.isConnected) return {state: 'detached'};
          if (!n.checkVisibility({visibilityProperty:true, opacityProperty:true}) || !n.getClientRects().length) return {state:'hidden'};
          if (n.matches(':disabled') || n.closest('[inert],[aria-disabled="true"]')) return {state:'disabled'};
        }
        switch (${JSON.stringify(action)}) {
          case 'text': return {value:first.textContent};
          case 'innerText': return {value:first.innerText};
          case 'texts': return {value:children.map(n => n.innerText)};
          case 'click': first.click(); return {value:true};
          case 'point': {
            if (first.closest('#log') && window.HubLogSettled && !window.HubLogSettled()) return {state:'moving'};
            first.scrollIntoView({block:'center', behavior:'instant'});
            const r = first.getBoundingClientRect(), x = r.left + Math.min(30, r.width / 2), y = r.top + r.height / 2;
            return first.contains(document.elementFromPoint(x, y)) ? {value:{x,y}} : {state:'covered'};
          }
          default: return {value:true};
        }
      })()`);
      if (!result.state) return result.value;
      if (Date.now() >= end) throw new Error(`${action} ${selector}${enabled ? ' with ' + enabled : ''} after ${timeout} ms: ${result.state}`);
      await ev('new Promise(done => { const timer = setTimeout(() => done(true), 100); requestAnimationFrame(() => { clearTimeout(timer); done(true); }); })');
    }
  }
  return Object.fromEntries(['ready','text','innerText','texts','click','point'].map(action => [action, (sel, opts) => run(sel, action, opts)]));
};
