// One update feed spans HTMX page swaps. Active turns still stream over SSE.
(() => {
  const scopeKey = 'lili.alert-scope';
  const desktopKey = 'lili.desktop-alerts';
  const scope = () => localStorage.getItem(scopeKey) || 'web';
  let cursor = '';
  let request;
  let retry;
  let failures = 0;
  let toastTimer;
  const tabID = crypto.randomUUID?.() || String(Math.random());
  const focusKey = 'lili.focused-chat';

  function focusChanged() {
    if (document.hasFocus() && !document.hidden) {
      localStorage.setItem(focusKey, JSON.stringify({tabID, time: Date.now(), session: document.querySelector('#chat-window')?.dataset.sessionId || ''}));
    } else {
      const current = JSON.parse(localStorage.getItem(focusKey) || 'null');
      if (current?.tabID === tabID) localStorage.removeItem(focusKey);
    }
  }

  function paintSettings() {
    const select = document.getElementById('panel-alert-scope');
    if (!select) return;
    select.value = scope();
    const button = document.getElementById('panel-desktop-alerts');
    const supported = window.isSecureContext && 'Notification' in window;
    button.disabled = !supported || Notification.permission === 'denied' || select.value === 'off';
    const enabled = supported && Notification.permission === 'granted' && localStorage.getItem(desktopKey) === 'on';
    button.setAttribute('aria-pressed', String(enabled));
    button.textContent = !supported ? button.dataset.unsupported : Notification.permission === 'denied' ? button.dataset.blocked :
      enabled ? button.dataset.disable : button.dataset.enable;
  }

  document.addEventListener('change', event => {
    if (event.target.id !== 'panel-alert-scope') return;
    localStorage.setItem(scopeKey, event.target.value);
    paintSettings();
  });
  document.addEventListener('click', async event => {
    const button = event.target.closest('#panel-desktop-alerts');
    if (!button || button.disabled) return;
    if (button.getAttribute('aria-pressed') === 'true') localStorage.removeItem(desktopKey);
    else if (await Notification.requestPermission() === 'granted') localStorage.setItem(desktopKey, 'on');
    paintSettings();
  });
  function showReply(session) {
    if (scope() === 'off' || (session.startsWith('tg:') && scope() !== 'all')) return;
    const toast = document.getElementById('panel-reply-alert');
    if (!toast) return;
    const focused = JSON.parse(localStorage.getItem(focusKey) || 'null');
    if (focused?.session === session && Date.now() - focused.time < 40000) return;
    const url = '/chat?' + new URLSearchParams({session_id: session});
    toast.href = url;
    toast.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { toast.hidden = true; }, 12000);
    if (document.hasFocus() || localStorage.getItem(desktopKey) !== 'on' ||
        !('Notification' in window) || Notification.permission !== 'granted') return;
    try {
      const note = new Notification(toast.textContent.trim(), {tag: 'lili-' + session, icon: '/static/favicon.svg'});
      note.onclick = () => { note.close(); window.focus(); location.assign(url); };
    } catch { /* The in-panel alert also works on mobile browsers without desktop notifications. */ }
  }

  async function poll() {
    if (request) return;
    const controller = new AbortController();
    request = controller;
    let delay = 0;
    try {
      const params = new URLSearchParams({cursor, timeout: cursor ? '25' : '0'});
      const response = await fetch('/panel/updates?' + params, {signal: controller.signal, cache: 'no-store', headers: {'HX-Request':'true'}});
      if (response.status === 401) return;
      if (!response.ok) throw Error();
      const page = await response.json();
      cursor = page.cursor;
      focusChanged();
      failures = 0;
      const events = page.events || [];
      window.dispatchEvent(new Event('lili:pulse'));
      if (!events.length || page.reset || events.some(event => !event.activity)) {
        window.dispatchEvent(new Event('lili:session-update'));
      }
      const replies = new Set(events.filter(event => event.reply).map(event => event.session));
      for (const session of replies) showReply(session);
    } catch {
      if (controller.signal.aborted) return;
      if (!failures) window.markHeartbeatOffline?.();
      failures++;
      delay = Math.min(30000, 1000 * 2 ** Math.min(failures - 1, 5));
    } finally {
      if (request === controller) request = undefined;
    }
    if (!controller.signal.aborted) retry = setTimeout(poll, delay);
  }
  window.addEventListener('focus', focusChanged);
  window.addEventListener('blur', focusChanged);
  document.addEventListener('visibilitychange', focusChanged);
  document.addEventListener('htmx:afterSettle', () => { paintSettings(); focusChanged(); });
  window.addEventListener('storage', e => { if (e.key === scopeKey || e.key === desktopKey) paintSettings(); });
  window.addEventListener('pagehide', () => {
    clearTimeout(retry);
    request?.abort();
    request = undefined;
    const active = JSON.parse(localStorage.getItem(focusKey) || 'null');
    if (active?.tabID === tabID) localStorage.removeItem(focusKey);
  });
  window.addEventListener('pageshow', () => { paintSettings(); focusChanged(); poll(); });
})();
